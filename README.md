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
