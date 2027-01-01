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

### Workflows v3 (experimental)

Use the SDK module with the generated types in its `workflow` subpackage.

```go
import (
    lc "github.com/refractionPOINT/go-limacharlie/limacharlie"
    wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)
```

[Generated methods](limacharlie/workflow_routes.go) list public routes
and their permissions. The [portable contract](limacharlie/workflow/README.md)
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
429 and 5xx responses. Two calls repeat reads: `Publish` polls its build
again, and the `WorkflowFleet...Pages` calls ask again for orgs that did not
answer. API-key clients keep a separate Workflows token
cache. A 401 invalidates the matching token for the next explicit call.
JWT-only clients must supply a fresh credential when it expires.
Use `errors.As` with `*lc.WorkflowError` for status and retry information.
When `lc.IsWorkflowOutcomeUnknown(err)` is true, read the actual state before
deciding whether to resubmit with the **same** idempotency key and payload.
A 202 receipt means accepted. Check the job before using it.

The service can be newer than your version of this SDK. A field of an answer
that this version does not know is left out of the result. To see it, pass a
context made with `lc.WithWorkflowAnswers`: it gets each accepted answer as it
was sent, with the paths of the unknown fields. They are not checked, so show
them and decide nothing by them. A release whose policy or bindings have such a
field is refused with `invalid_response`, because a person approves it. Upgrade
to read it.

For replay, call `WorkflowCreateReplay` once. While the state is `evaluating`,
poll `WorkflowGetReplay` using the returned replay ID. Keep revisions as
decimal strings. A result of `matched`, `different`, `incomplete` or
`nondeterministic` includes a comparison with the same state. Execution
failures (`failed` and `timed_out`) and pending evaluations have no comparison.
An inconsistent create response leaves the outcome unknown.

#### Publish and activate

1. Decode a portable bundle with `wf.Decode[wf.Bundle]`. Uploads need no
   settings: the API answers with signed URLs, and only
   `https://storage.googleapis.com` is accepted. To allow only one bucket, set
   `WORKFLOWS_UPLOAD_BUCKET`. It and `WORKFLOWS_UPLOAD_ORIGIN` can only narrow
   what is accepted. For a trusted emulator only,
   `WORKFLOWS_LOCAL_UPLOAD_ORIGIN` specifies an exact origin including port,
   allows HTTP and replaces the host and bucket checks. Keep signed URLs
   private.
2. Call `org.Publish(ctx, bundle, wheelsByDigest, key, targets...)` with a
   deadline. Omit targets for this org or specify up to 2048 distinct orgs
   in one region. An explicit list includes the caller only if listed.
   Each target needs `workflow.set`. Publish sends all source inputs and
   locked wheels once. A `completed` build means the regional suite passed
   and grants were delivered. You can write the policy immediately.
   Save the returned `PackageSHA256`. For interrupted uploads reuse the same
   key and bytes. Server verification is required even for existing slots.
   On a lost compile reply, `WorkflowError.BuildRequest` holds the exact
   request for an explicit `WorkflowCompileProject` retry.
   When the wait ends with `unavailable` or `context.DeadlineExceeded` and a
   build is returned, the build goes on: call `WorkflowGetBuild` with its
   `BuildID`. When none is returned, call `Publish` again with the same key
   and bytes.
3. To render records offline, `lc.PackageSHA256(entries)` takes
   `[]wf.SourceEntry` with the size and SHA-256 of every input. Include each
   source path, then separate entries with empty paths for project, lock,
   pylock, suite and each wheel. Count workflow.toml as both source and
   project. Use `lc.ProfileSHA256(profile)` on a `wf.Profile`.
4. Save a version 3 `workflow` draft with `package_sha256` and `profiles`.
   Write an enabled version 3 `workflow_policy` under the same name with
   `package_sha256`, `profile`, `profile_sha256` and the desired grants.
   That write activates it. Editing just the draft leaves the live release
   alone. Use `WorkflowGetActivationStatus` or `WorkflowListActivationStatusPages`
   to observe the result with `workflow_policy.get`.
5. Review is optional. If `require_review` is true, a user or API key
   with `workflow.approve`, also the one who saved the policy, can call
   `WorkflowGetReviewTarget` and submit `WorkflowAddReview` with the release,
   proof, revision, decision and a unique idempotency key. The review target reports `CanReview`.

#### Keyed starts, history and fleet status

- `WorkflowStartRun` takes `Key`, `DelaySeconds` or `StartAtMS`, and
  `Flush`. Starts with the same key join one batch; the receipt's `Outcome`
  says whether a run `started`, was `queued` or is `pending`. Webhook
  deliveries set the same fields in `WorkflowWebhookRequest.Keyed`, which are
  signed with the delivery (signature v2, see `WorkflowWebhookSignature`).
- `WorkflowChangeRecords` writes several table records in one call.
- `WorkflowListReleaseHistoryPages` lists a policy's retained releases,
  newest first. `WorkflowRollback` returns to one of them (by release or
  `Back: N`) with one policy write: the retained release's policy plus the
  current live controls. A release outside the history must be published
  again.
- `WorkflowFleetActivationsPages` lists policy status across your
  organizations. An org whose region gave no usable answer is listed with state
  `unknown` and reason `SITE_UNAVAILABLE`. With `NOT_SUPPORTED` its region
  cannot answer this yet, so it may have workflows that nobody read, and with
  `NOT_OPEN` Workflows is not open in its region.
- `WorkflowFleetAttentionPages` lists the runs that need a person across your
  organizations. An empty list is not an all-clear for organizations that
  nobody asked: `Asked` and `NotAllowedCount` of the first page say how many
  the list is about, and how many are left out because you lack the permission.
  With `Order` the wait that ends first comes first, and with `ByWorkflow` there
  is one row for each workflow that failed.
- `WorkflowFleetStop` and `WorkflowFleetLift` stop a workflow in many
  organizations and bring it back. Use `DryRun` first, and read the result of
  each organization. `WorkflowFleetStopChangesPages` lists what a stop leaves
  behind, such as hosts that stay isolated.
- `WorkflowListReviewQueuePages` lists releases awaiting review.
- `WorkflowGetRunGraph`, `WorkflowGetStepIo`, `WorkflowGetPlanView`,
  `WorkflowGetHealth`, `WorkflowListHealthPages` and `WorkflowListQueuePages`
  read a run's graph, a step's input and output, the plan, policy health and
  the keyed-start queue.
- `WorkflowGetItemLabels` returns the keys that the author gave the items of a
  map, such as a host name, for up to 100 jobs. Every other answer has them
  hashed. They are values of the run, so the policy has to let people see values.
- To find the step that failed, call `WorkflowListJobsPages` with a `State`
  (`failed`, `blocked`, `timed_out` or `needs_resolution`). If none has a job,
  look in `subflow` (the step waits for a child run that needs resolution) and
  `cancelled`. A job whose step started a child run has its ID in
  `ChildRunID`: list the jobs of that run next.

#### Infrastructure as code

Select each hive explicitly with `SyncOptions.SyncHives`. All five hives
in `OptInSyncHives` stay out of `KnownHives` and `SyncAll()`. Ordinary
`SyncPush` writes the draft before the policy, leaves equal records alone,
and prunes only with `IsForce`. Dry runs compare records locally.
`SyncPushWithReport` with `ContinuePastRefusedRecords` reports permanent
refusals by hive and key. Inspect `ErrorCode`, `ReasonCode` and `Field`
on the refused record, `RESTError` or individual `BatchResponse`.
Its `Warnings` name the policies that were written although something in them
has no effect, such as a channel that does not exist. Show the `Message`: the
push succeeded. Only the push that writes the policy has them.
Conflicts and transient failures still stop the push.
