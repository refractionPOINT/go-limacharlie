# Changelog

All notable changes to this SDK are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). This repository publishes no tags and no GitHub Releases, so consumers pin a commit and Go resolves a pseudo-version from it. "Unreleased" therefore means "on `master`", and the first release heading will appear here if and when the repository starts tagging.

This file starts at the entry below. Changes made before it are not reconstructed here; use `git log` for those.

## Unreleased

### Workflows: the records of a table, starts that wait for a review, and what can be tried again

These need a later workflow service than all other Workflows sections here.

- `Records` of `RecordUses` is how many records a table has, which are lost when it is deleted. With `RecordsAtLeast` it has at least so many. Only the first page has it. It is nil when the number is not known, which does not mean that the table is empty: the service could not count them, or the table is turned off, has expired, is gone or has an access tag.
- `Limit` of `StartsWaitingForLimit` has the new value `review`: only an update of the policy allows these starts, and it waits for its review. `Waiting` stops at 10,000 then. A list has up to 13 entries.
- `CanRecover` of `Job`: `WorkflowRecoverRun` takes this job now, if the caller has its permissions. It is false when the service would refuse it, and when it had no time to find out.
- `CannotApprove` of `ApprovalDetail`: nobody can approve this as things are now, and it can only be denied. `connection_changed`, its one value, says that the connection of the action or its Secret is another one by now, is gone, or is turned off or expired. `MayDecide`, `CannotDecide` and `Deciders` are then about who may deny it.
- A step that waits for its turn to call LimaCharlie has the reason `capacity` and one of five new values of `DetailCode`: `calls_per_second`, `cases_calls_per_second`, `new_cases_per_minute`, `history_reads_per_second` or `cases_busy`. It makes its call later by itself, and nothing is lost.

### Workflows: every stop of a workflow, where a run failed, and starts that were lost

These need a later workflow service than the other Workflows sections here.

- With `max_active` reached, a start by a D&R rule, a webhook or a schedule waits for the end of a run, up to `max_start_delay_seconds` of the policy. So `Waiting` of the limits `max_active` and `queue_full` can be above 0.
- `Limit` of `StartsWaitingForLimit` has two new values, `stopped` and `paused`: a stop or a pause ended starts that waited. `LastLostMS` is when the last start was lost. A list has up to 12 entries.
- `OtherStops` of `ActivationStatus` are the stops that hold a workflow beside `Stop`, at most 16, and `OtherStopsMore` is how many more there are. `EarlierStops` are those that ended runs of it and hold it no more, with who lifted them in `Lifted`. `WorkflowFleetStopChanges` lists what these runs left behind. Only `WorkflowGetActivationStatus` has these fields.
- `LastFailedAt` of `WorkflowFleetActivation`, and `FailedAt` of `AttentionItem` and of the recent runs of `Health`, are the step where the run failed. `DeniedStep` of `Run` is the step that a person denied, with its `Workflow` when it is in a child run. `Use` of an `Event` is what its step does.
- `WorkflowFleetAttentionTotals` has `WaitingFor`, which only the numbers of an org had before, `UnclearWaitingFor` (what the runs in `Unclear` wait for beside their outcome) and `StartLimitLost` (how many workflows in `StartLimit` lost starts). `AttentionCounts` has the last two as well.

### Workflows: what holds every alert that waits to start a run

These need a later workflow service than the other Workflows sections here.

- `Limit` of `StartsWaitingForLimit`, in `Health.StartsWaitingForLimit` and `AttentionItem.Limits`, has five new values: `start_pace` (the organization asks for more starts than its part of the region), `max_active`, `queue_full`, `run_budget` and `platform_delay` (a fault or a delay of the service). With the last four `Waiting` is 0: they are only about alerts that were lost. Both lists have up to 10 entries.
- `Scope` of such an entry, for `max_starts_per_hour` and `run_budget`, says whether the limit is that of the `workflow` or that of the `organization`. One list can have both.
- `ExpiredLastHour` counts every alert that was lost: it waited too long, the last try to start its run failed, or a limit refused it at once.
- `Health.NeedsResolution` is how many runs have an action of which nobody knows whether it was done, also those that ended, up to 1,000. They are in neither `Active` nor `Waiting`.
- `Run.Reason` is `start_pace` while an accepted run waits for the part of its organization. It was accepted at `CreatedMS` and begins at `NotBeforeMS`. `delayed` stays for the delay that the caller asked for. `Receipt` of a start has both too, as `Reason` and `NotBeforeMS`.
- `ActiveRuns` of a revocation preview and of the uses of a record now counts the runs that wait for somebody to say what became of an action too, unless they have ended.
- `StaleReference` of `WorkflowError` is the record that `Remedy` is about, by its own kind and name.
- When a connection or its Secret was changed, replaced, turned off or deleted after the run began, a step that uses it cannot go on, and the reason is `CONNECTION_CHANGED`. An approval that waits for such a step can only be denied. `WaitsFor` of an `AttentionItem` has `approval` when nobody can tell whether the caller may decide it.
- A step that the service is too slow to send tries again for 10 minutes, and no longer for 60 seconds.

### New permissions: `endpoint_control_policy` and `endpoint_control_rule` hives

- `KnownHives` and `SyncAll()` now include `endpoint_control_policy` and `endpoint_control_rule`, the record types of Endpoint Control. Reading them needs `app_control.get`. Writing and removing them needs `app_control.set`, and the writer must be able to read each Lookup that a rule names. These are the permissions that `app_control_policy` and `app_control_rule` need, so a key that syncs those needs nothing new. A full sync with a key without `app_control.get` fails unless `SkipUnauthorizedHives` is set.
- `app_control_policy` and `app_control_rule` stay in the sync until the API no longer has them. From then on a fetch skips them (reason `unknown_hive`).
- A region that does not have the new types yet skips them in a fetch in the same way.

### Workflows: what a run waits for, the names of map items, and why a version cannot be used

These need the next workflow service.

- **Breaking:** `Run.WaitsFor` is a pointer to a list, and is there for each run that has not ended. An empty list means that the run waits for no person. Nil means that the service could not tell, or that the caller may not see the content of the run (`ContentWithheld`). `AttentionItem` has `WaitsFor`, `Deciders` and `DecidersMore`.
- **Breaking:** `FailedStep` of `Run` and `BlockingChild` is now `FailedAt`, with the `StepID` and the `Use` of the step. `HandledFailures` has the `Use` too.
- **Breaking:** `TargetsWithheld` of `RunChange` and `HeldAction` is a text: `permission` (the caller lacks `workflow.approve`) or `restricted_run` (an access tag restricts the run).
- **Breaking:** `EarlierVersion` of `RecordUse` is now `UnusableBecause`: `changed`, `recreated` or `secret_gone`.
- `WorkflowGetItemLabels` returns the keys that the author gave the items of a map, for up to 100 jobs of a run. It needs `workflow.run.get` and `workflow.evidence.get`, and a policy that lets people see values.
- `VersionBecause` (`turned_off` or `expired`) and `VersionExpiredAtMS` of `ActivationStatus`, `WorkflowFleetActivation` and `WorkflowError` say why the saved version of a workflow cannot be used.
- `LiveSinceMS` of `ActivationStatus`, `WorkflowFleetActivation` and `ReleaseHistoryEntry` is since when new starts use the release. With `Health`, a `WorkflowFleetActivation` has `StartsLastDay` and `FailuresLastDay`, and with `LastDayAtLeast` there may be more of both.
- `ApprovalDetail.CannotSend` says that an approval would send nothing because of a value in the request. `WaitCounts` has `OnOthersOrOutcome`. The reason `inspection_no_time` says that the policy keeps values for 0 seconds.

### Workflows: what uses a connection or a table, and more of what waits for a person

These need the workflow service after the next one.

- `WorkflowListRecordUses` lists the releases that use a `workflow_connection` or `workflow_table` record, also through a pinned child, with their unfinished runs. `LastCheck` is what the last check of the connection found. It needs `workflow_policy.get`.
- **Breaking:** `WorkflowPreviewRevocation` no longer takes the selectors `connection` and `table`: no revocation names them.
- **Breaking:** `MayDecide` and `CannotDecide` moved from `Deciders` to `ApprovalDetail`, beside the new `MayDecideFromMS`. They are there without `Deciders` too. `PendingApproval` has at most 5 `Deciders`, and `DecidersMore`.
- `Run` in `WorkflowListRuns` has `PendingOutcomes`: the actions of which nobody knows whether they were done. `Run` also has `NextTryMS`, `SandboxWaitMS`, `StepData`, `EndsWithParent` and `DetailCode`, and `Job` has `Within` and `MissingValue`.
- `AnswerField.Members` are the places below a field that an answer must have too. They count from the start of the whole answer, as `Pointer` does: `/json/ticket/id` for the field `/json/ticket`.
- `Job.CanCheckAgain` says that `WorkflowReconcileRun` takes the outcome `lookup` for the job, and `Job.CanGoOn` that the run goes on once somebody settled the action.
- Also new: `Diagnostic.Command`, `ActivationStatus.Warnings`, `PolicyWarning.Secrets`, `PolicySave.First`, `StepSide.Response`, `Finding.AnswerMissing`, `Extension` and `Action` of an `Obligation`, `Health.SandboxWaitingNow`, and `DetailCode` of an `AttentionItem`.
- `WorkflowFleetRequest.Tag` keeps the workflows with a tag, and an item has the `Description` and the `Tags` of the workflow. `WorkflowFleetLongestWait` puts the run that has waited longest for a sandbox first.
- `WorkflowError` has `DetailCode`, `Remedy` and `CannotDecide`.
- **Breaking:** the fleet lists need that service in every region: an organization in a region with an earlier one makes the page an `invalid_response`, because `AttentionWaits.ApprovalOnCaller`, `ApprovalOnOthers` and `StopChangeCounts.Unclear` are always there now.
- **Breaking:** `ReportLostStartsRequest` has no `Reason` any more.

### Workflows: starts of rules that lack an input

These need the workflow service after the next one.

- `Run.InputsMissing` names the inputs of a D&R rule that the event had no value for. The run began without them, because the input schema of the workflow does not require them.
- `RuleFault` of `Health` and `WorkflowFleetAttention` counts the starts of rules that did not fit the workflow, and `Inputs` names the inputs that the last one was about. `Reason` is `input_missing`, `input_invalid` or `key_missing`. The reasons of before are gone.

### Workflows: why a service refused a step, and answers with less to enter

These need the next workflow service.

- `StepIO` has `Response`: what a service or an extension said when it refused the step (`http_refused`, `extension_refused`). A step has `Output` or `Response`, never both.
- `PendingApproval`, `RunChange` and `HeldAction` have `Extension` and `Action`: what an `extension.request@1` calls.
- `AnswerField.Required` now means that every later path of the flow reads the field without a default. `SomePaths` marks one that only some paths read: the answer can lack it, and `AnswerMissing` of the `Receipt` then names it. A run that takes such a path fails there.

### Workflows: a flow can call the actions of extensions, and a template's files come with their own call

These need the next workflow service. The contract is the one of its new Python environment.

- `ExtensionInput` and `ExtensionResponse` are the input and the answer of `extension.request@1` and `extension.read@1`, with which a flow calls an action of an extension. `ExtensionRefusal` is what an extension said when it refused. `Extensions` of `Capabilities` and `Read` lists the actions, each as `extension/action`, and `ExtensionCalls` of `ReviewTarget` shows them to the person who approves the release.
- `Account` of `EntityCard` says whether a user is a `person` or a `service`, when a source says so.
- `WorkflowGetStarter` returns the files of one template of the service. It checks that the answer is a whole project, locked for the generation that was asked for.
- **Breaking:** `Starter` has no `Files` any more: `WorkflowGetAuthoringCatalog` only describes the templates.

### Feedback: the playbook that an answer starts can act on the organization

- `PlaybookCredentials` in `RequestApprovalOptions`, `RequestAcknowledgementOptions` and `RequestQuestionOptions` names the API key that the playbook runs with, as a `hive://secret/<name>` reference to a secret the caller has access to. Without it the playbook gets no SDK, as before.
- `SlackSigningSecret` in `FeedbackChannel` and `FeedbackChannelUpdate` is the Signing Secret of the Slack app, with which every click is verified. A Slack channel needs it for requests with `PlaybookCredentials`.

### Workflows: who and what is behind an indicator, and where IP addresses are

These need the next workflow service. The contract is the one of its new Python environment.

- `EntityResolved` is the answer of `entity.resolve@2`, which finds the one person or machine that has an email address, a host name, an IP address, a sensor or an account. `EntityCard` (`entity.get@1`) is what belongs to it, and `EntityActivity` (`entity.activity@1`) what happened around it.
- `IpLocateResult` is the answer of `ip.locate@1`: the location and the network of up to 1,000 IP addresses.
- `OptionalPermissions` of `AdapterOperation` says what is missing without each permission that an operation can do without, and `Limits` has the limits of that operation.
- **Breaking:** `entity.resolve@1` is gone, and with it `EntityInput` and `EntityResult`.

### Workflows: an oauth2 connection can sign in with a private key

This needs the next workflow service.

- `WorkflowClientAuthPrivateKey` (`private_key_jwt`) is a third value of `ClientAuth`, for a token service that wants a signed statement and no client secret, such as Okta or Microsoft Entra ID. The secret of the connection is then JSON with `client_id` and `private_key`, and `key_id` or `certificate` if the token service needs one of them.

### Workflows: a run that a person denied is no failure

These need the next workflow service.

- `DeniedLastHour` and `DeniedLastDay` of `Health` count the runs that a person denied. Such a run is `blocked` with the reason `denied`, and is no longer in `FailuresLastHour` and `FailuresLastDay`, nor in a list of runs with the state `failed_any`.

### Fixed: a push subscribes every extension it can, whatever the order

- `SyncPush` subscribed the extensions of a configuration in a random order, and stopped at the first one that failed. An extension that writes to the configuration of another one while it is subscribed could come first, wait for the other one and fail the push. Extensions are now subscribed in the order of the `extensions` list.
- An extension that is refused, already in progress or does not answer in time is tried again after the others, as long as each pass subscribes at least one more. So a list in another order works too, such as one sorted by name, or the merged list of a configuration with `include`, whose order is still random. Any other failure stops the push, as before.
- When a push still fails, the error names every extension that is not subscribed, and the returned operations hold every one that is known to be. Once an extension failed, the push stops trying about 100 seconds after it started on the extensions, so more than one push can be needed for a long list.

### Workflows: alerts that a rule could not hand over, and the new Python environment

These need the next workflow service.

- `RuleFaults` of `Health` says why D&R rules matched and could not start the workflow, how often, when the last time was and which rule it was. `State` is then `alerting`.
- `WorkflowFleetAttention` has the kind `rule_fault`: workflows that a rule could not start in this clock hour or the one before. As with `start_limit`, such a row is about a workflow and not a run. It has `RuleFaults`, and is listed and counted only when `Kinds` or `CountKinds` names it.
- `Extension` of an `AdapterOperation` in the catalog names the extension and the action that a policy needs in `extensions` for this operation.
- `Detect` of `Detection` is the event that the rule matched. When it is too large, it is left out and `DetectOmitted` says so.
- `By` of a `Result` says who answered a signal or decided an approval, as `user:<user ID>` or `apikey:<key ID>`.
- Changed: `Detection` of `CaseInput` is a `*CaseDetection` with named fields and no longer an `Object`. The operation is `cases.create@2` now.
- Removed: `SearchInput` and `SearchResult`, with `search.query@1`. `SearchInput2` and `SearchResult2` read a search page by page.
- The requests no longer send `Accept: application/json; errors=detailed`. That service gives the reason and the sentence of a refusal to every client, so `Reason` and `Message` of a `WorkflowError` stay as they are.

### Workflows: why a replay in the list timed out

- `Reason` of `ReplaySummary` is `no_sandbox` when the replay found no free sandbox in time, as `Reason` of `Replay` says it already. This needs the next workflow service.

### Workflows: why a release waits for a review although nobody saved the policy

These need the next workflow service.

- `Renewed` of `ReviewTarget` and `ActivationStatus` names the records whose change made the service prepare the release again, such as a connection or a Secret. `Child` is the child workflow whose policy names the record. `ReleaseSummary` and `ReleaseHistoryEntry` have it too, also after a decision, and `WorkflowFleetActivation` has it while the release waits, with at most 8 records.
- `Expired` of `ListActivationStatusRequest` lists the workflows whose policy expired, the last one first. No other list has them. It does not go with `Workflow`.
- `BlockingChild` with the `Remedy` `save_policy` is the child workflow that somebody changed. Saving the policy of the parent again accepts the change.

### Fixed: the status of a workflow whose policy has just expired

- `WorkflowGetActivationStatus`, `WorkflowListActivationStatus`, `WorkflowGetHealth`, `WorkflowListHealth`, `WorkflowGetRelease`, `WorkflowGetCurrentRelease`, `WorkflowGetReviewTarget` and `WorkflowAddReview` no longer refuse the whole answer when the policy expired while the answer was on its way, or when the clock of this computer is ahead.

### Fixed: `firehose` accepts every port

- The `firehose` tool refused a port above 32767 in `--listen_interface` ("port is invalid"). It takes 0 to 65535 now, and refuses a negative one.

### Workflows: alerts that wait for an hourly limit

These need the next workflow service.

- `WorkflowFleetAttention` has the kind `start_limit`: workflows whose alerts wait for a place in an hourly limit of the policy, or expired while they waited. Such a row is about a workflow and not a run. It has `Limits`, and no `RunID`, `ReleaseSHA256` or `State`. The kind is listed and counted only when `Kinds` or `CountKinds` names it.
- `StartsWaitingForLimit` of `Health` says for each limit how many alerts wait, since when, and how many expired. `StartsWait` of a `HealthEventBody` with the kind `limit_reached` says that further alerts wait and are not refused.

### Workflows: a note with a denial, who may decide, and what a blocked workflow needs

- `Note` of `AddReviewRequest` and `DecideRequest` says in one line of at most 512 characters why you deny or revoke. An approval takes none. It is in `ReviewNote` and `DecisionNote` of the answers, beside who decided.
- `MayDecide`, `CannotDecide` and `MayDecideFromMS` of a pending approval say whether you can decide it, and why not. `WaitsOn` of `ListRunsRequest` is `caller` or `others`, and `WaitCounts` counts both.
- `Remedy` says what a person has to do before a blocked workflow runs again.
- `Workflow` and `Operation` of `Receipt` and `HeldDecision` name what was decided. `WorkflowDecideHeldAction` returns `invalid_response` for a service that leaves them out.

### Workflows: runs that wait for a sandbox

These need the next workflow service.

- `WorkflowFleetAttention` has the kind `waiting_for_sandbox`: runs with a Python step that has waited for a sandbox for more than 5 minutes. Such a run goes on by itself, so the kind is listed and counted only when `Kinds` or `CountKinds` names it. Without them you get `failed`, `waiting` and `unclear`, as before. A region with an older service refuses the kind, and its organizations are then in `Unknown`.
- `SandboxWaitSinceMS` of `Run` and `Job` says since when a step has waited, and `SandboxWaits` of `Health` counts the runs that wait long.
- `Triggers` of `Health` is an empty list, and not nil, when no trigger can start the workflow now, for example while it is paused.
- `Operation` of `StepSide` names the operation of a step in the comparison of a replay.

### Removed: what the workflow service said about records that changed after an approval

The service no longer makes a release of its own when a record that a workflow uses changes, so it does not send these any more.

- The types `ReleaseCause`, `ChangedRecord`, `ChangedField`, `RecordEditor`, `NewRecord`, `UnreviewedChanges`, `ClearedStop` and `ChangeRefusal`.
- The fields `Cause`, `NeedsSave`, `ChangeRefusal`, `NewRecords`, `NewRecordsMore`, `Unreviewed` and `ClearedStops` of the types that had them, `NeedsSave` of `WorkflowFleetActivation` among them.
- The limit `record_changes_per_hour`.

### Workflows: what a reviewer has to know, and connections to AWS and Google Cloud

These need the next workflow service. With an older one the new fields are empty.

- `WorkflowSharedConnection` has the kinds `WorkflowConnectionAWS` (with `Region`, `Service`, `RoleArn` and `ExternalID`) and `WorkflowConnectionGoogle` (with `Scope` and `Subject`). The service signs each request. Before, `WorkflowGetSharedConnection` failed for such a record.
- `Reads` of `WorkflowSharedConnection` declares the searches that a workflow may send as a `POST` without an approval, with `http.query@1` (`HttpQueryInput`, whose `Entry` names one of them). `DeclaredRead` of an `HttpEndpoint` marks such a call for a reviewer, and `Entry` there and in `OutsideCall` says which one it is.
- `ReviewTarget` also has `PolicySaves` and `ApprovalTakenBack`: what happened since the last approval, and who did it.
- `ExpiresAtMS` of `ActivationStatus`, `Health`, `Release`, `ReviewTarget` and `WorkflowFleetActivation` is when the policy expires. Nothing starts from then on.
- `LastReason` of `WorkflowFleetActivation`, and `Reason` of `RecentRun` and `AttentionItem`, say why a run ended as its state says.
- `WithheldFields` of `HttpResponse` names the credentials in the answer of an outside service that a step did not get. `CredentialFields` of `HttpEndpoint` names those that a step asked for by name.
- `CapturePolicy.Fields` and `InspectFields` of a policy take any field but a credential, and only the last name of a place counts, as in the service: `create.json.token.id`, `input.headers` and `input.session_id` are allowed now. The names of a credential end with `password`, `passwd`, `passphrase`, `secret`, `authorization`, `token`, `jwt`, `api_key`, `access_key`, `private_key` or `secret_key`, in any spelling. A page mark such as `next_page_token` is none.
- `Checked` of `Probe` says what an "ok" of `WorkflowCheckConnection` stands on: `signed_in`, or `form_only` when nobody asked the service. `Code` can have a cause after a dot, such as `token_refused.invalid_client`: compare the part before the dot.
- `Record` of `WorkflowError` is the record that `WorkflowGetActivationStatus` did not find.

### Workflows: an update that waits for its review, and a stop that works at the first press

These need the next workflow service. With an older one the new fields are empty.

- **While an update waits for its review, or after it was denied, new starts go on with the release before it.** `Standing` of `ActivationStatus`, `FleetActivation` and `WorkflowFleetActivation` is that release: its own `State` and `Reason`, since when new starts use it, and in `LostTriggers` the ways to start it that the update took away. It is nil when nothing runs until the approval. `State` and `ReleaseSHA256` are those of the update, as before, and `WaitingSinceMS` says since when it waits. `Standing` of a `HealthEventBody` marks an event about that release.
- **Fixed: a denial or a revocation that took effect no longer returns `invalid_response`.** The service takes `WorkflowAddReview` with `deny` or `revoke`, and `WorkflowRevoke`, also when somebody changed the object since you read it. So do not compare the revision or generation in the answer with the one that you named: it can be any, also a lower one. `approve` and `WorkflowClearRevocation` need the current one, as before.
- `WorkflowCancelRun` and `WorkflowCancelBuild` no longer need `ExpectedRevision`. An older service refuses the call without it (`Status` 400).
- `WorkflowFindPackage` returns the package that a workflow record names by its `package_sha256`. Take the `ArtifactSHA256` of the answer for `WorkflowGetPlanView`, `WorkflowGetBlob` and `WorkflowDownloadPackage`. It needs `workflow.get`. An older service answers `unavailable` with the reason `NOT_SUPPORTED`.
- New codes of the `Warnings` of a policy: `running_version_loses` (the policy takes something away that the release before it uses while the policy waits for its review), `child_update_waits` (the update of a child workflow is not approved) and `lookup_not_found` (a step reads a lookup that does not exist). `BlockingChild` also names a child that is paused, with the reason `POLICY_PAUSED`.
- A build whose source does not compile has a `Message` and a `Hint` for each mistake.
- `WorkflowSharedConnection` has `Scope`, `TokenParams` and `ClientAuth`, for a connection of kind `oauth2` that signs in with a client ID and secret alone (client credentials). Before, `WorkflowGetSharedConnection` failed for a record with one of them. The type has a map now, so two of them can no longer be compared with `==`. `Code` and `Message` of `Probe` say why `WorkflowCheckConnection` could not sign in.
- `ACLScopes` of `Run` and `QueueEntry` are the access scopes (`acl:`) that the content of a run is under. `ContentWithheld` of `Run` says why you do not see that content, and `Withheld` of `QueuePage` how many entries of the page are left out for it. A refusal for it has the reason `ACL_CONTENT_RESTRICTED`.
- `LateStartsLastHour` and `LostStartsLastHour` of `Health` count the starts of D&R rules that ran late, and those that never ran. `LastLateStartMS` and `LastLostStartMS` say when the last one was.
- `ConnectionProblems` of `Health`, `FleetActivation` and `WorkflowFleetActivation` says that connections of a workflow cannot sign in: how many (`Count`), and the first of their codes (`Code`: `credential_incomplete` or `token_refused`, and others may come). `State` and `Alerts` stay as they are. In `Health` it needs `workflow_policy.get`. For many organizations it comes with `WorkflowFleetRequest.Health`.
- `Image` of `Job`, `Event` and `Build` is the SHA-256 digest of the sandbox image that ran, when a region ran a replacement, with a security fix, of the one that the `workflow.lock` of the package names. It is empty when the image of the lock ran.
- `Form` of `HttpSendInput` is the body of an `http.send@1` in the form that HTML forms use. It needs a project on generation 7 of the toolchain. `Omitted` of an `HttpResponse` can be `invalid_json`.
- `SearchInput2` and `SearchResult2` are the arguments and the answer of the read `search.query@2`, which gives a search in pages. `Cursor` goes back for the next page, `Stopped` says why the page ends, and `Missing` counts what it passed over. It needs generation 7 too.
- `WorkflowGetAuthoringCatalog` takes a `Generation`: `newest`, or the ID of a generation of the toolchain. The answer is then for that one, and its `Generations` lists all that the region builds with, the newest first. The ID is the SHA-256 of the canonical JSON of the `catalog`, `compiler` and `runtime` of a lock. A generation that the region does not build with is refused with the reason `UNSUPPORTED_VERSION`, and an older service refuses the field (`Status` 400).

### Workflows: runs are kept for 30 days, and usage of one day

- The Workflows service keeps a run for 30 days after its end, and not for 90. So `SinceMS` of `WorkflowFleetAttention` finds no failed run from before that, `WorkflowObserveRuns` takes a window of at most 30 days, and `By` and `Reason` of a stop are empty from 30 days after its lift on. The history keeps an event for 60 days. `RetentionSeconds` of `CapturePolicy` is at most 2592000 (30 days), as before.
- `WorkflowRunUsage` takes one UTC day as its `Period` too (`2026-12-25`). Before, only a month was accepted. A day has no split by source, and a budget is still for a month.
- `Usage` has new fields, which are empty when the service does not count them yet: `RunsStarted`, `StartedByTrigger`, `PythonSteps`, `PythonMS`, `PythonMSAtLeast10S`, `StepsByKind`, `RunsByPythonTime`, `RunsBySteps` and `KeptBytes`.

### Changed: a page of historic records has 60 seconds, once

- `HistoricalDetectionsLimited`, `HistoricEventsLimited` and `AuditLogsLimited` wait up to 60 seconds for a page, and do not request it again after that time-out. A shorter deadline or a cancellation of the `ctx` you pass still ends the call first. They waited 30 seconds and requested the page up to four times. The API searches events and audit logs for up to 50 seconds without a match before it gives up, so a slow search ended after 2 minutes with a bare time-out, and the error of the API that says why was never seen. Other failures are retried as before. `HistoricalDetections`, `GetHistoricEvents` and `GetAuditLogs` do not change.

### New permissions: Workflows in many organizations

- `WorkflowFleetAttention`, `WorkflowFleetStopChanges` and `Health` of `WorkflowFleetActivations` need `workflow.run.get` in each organization. The targets of the changes need `workflow.approve`. A client with a user API key and a list of `Permissions` needs both in its list for `WorkflowFleetStopChanges`: otherwise the call is refused before it is sent.
- `WorkflowFleetStop` and `WorkflowFleetLift` need `workflow.revoke` in each organization.
- `WorkflowFleetStopStatus` and `WorkflowFleetStopStatusPages` need `workflow_policy.get` in each organization.
- `MonitorWarnings` of `Health` needs `workflow_policy.get`. Without it the rest of the health is there as before.
- `WorkflowFleetHeldActions` needs `workflow.run.get` in each organization, and the targets in it `workflow.approve`. `WorkflowFleetDecideHeld` and `WorkflowDecideHeldAction` need both. A client with a user API key and a list of `Permissions` needs both in its list for the first two.
- `WorkflowSearchRecords`, `WorkflowSearchRecordsPages` and `WorkflowChangeRecords` need `workflow.evidence.get` as well: a record can hold what a run read.

### Workflows: a change is refused when somebody changed the object since it was read

- `DefaultCatalog` is the catalog of generation 6. `cases.merge@2` takes the version that the workflow read of each case (`CaseMergeInput2`), and `adapter.enable@3` and `adapter.disable@3` the `Version` that the new read `adapter.get@1` gives (`AdapterSwitchInput`, `AdapterView`), which needs the permission `cloudsensor.get.mtd`. When the object has another one by then, nothing is changed. `mail.quarantine_copies@2` refuses when the message that the workflow decided on changed.
- **The earlier versions of these operations are gone from the catalog, and their types from the package**: `adapter.enable@1`, `@2`, `adapter.disable@1`, `@2`, `cases.merge@1` (`CaseMergeInput`), `cases.note@1`, `cases.note_receipt@1` (`CaseNoteLookupResult`), `cases.receipt@1` (`CaseLookupResult`), `cases.update@1` (`CaseUpdateInput`), `event.around@1` (`EventAroundInput`, `EventWindow`), `mail.message@1` (`MailMessage`), `mail.quarantine@1`, `mail.quarantine_copies@1`, `sensor.get@1` (`SensorInput`, `SensorOutput`) and `sensor.list@1` (`SensorPage`).
- `FilledHeaders` of `HttpEndpoint` names the headers whose value the run fills. `HostReadable` and `TokenHostReadable` are an international host name in its own letters: show it beside the `xn--` form, never instead of it.
- `By` and `Reason` of `Stop` can be empty: who stopped a workflow and why is kept for 30 days after the stop was lifted.

### Workflows: who stopped a workflow, and what waits or is lost

These need the next workflow service. With an older one the new fields are empty.

- `WorkflowFleetStopStatus` and `WorkflowFleetStopStatusPages` say where one stop holds or was lifted, and who made and lifted it, when and why. `Workflow`, `PackageSHA256` and `ViaChild` of `Stop` say what is stopped, also when it is a child workflow. The second one returns `ErrWorkflowIncomplete` when its pages are not about all organizations that the first page counted.
- A region starts only so many runs a minute. `StartsHeldLastHour` and `StartsDroppedLastHour` of `Health` say how many starts waited for that or were dropped, and `NotBeforeMS` of a `Run` when a run that was accepted for later begins. The event `workflow_starts_late` then has the reason `start_pace`.
- A request that is refused with the reason `CAPACITY_BUSY` did nothing: send it again after `RetryAfterMS`, with the same idempotency key.
- `SlowHandoffsLastHour` of `Health` counts the steps that waited because the service was slow to send their request, and `MonitorWarnings` names the channels of the `monitor` that can deliver no message.
- `Detail` and `DetailCode` of `MonitorStatus` say why nobody got a message, `Outcome` how the wait of an alert ended and `RaisedMS` when it was raised. `Incomplete` of `Monitors` says that the service could not read an alert that belongs in the list.
- `WaitingSinceMS` of `AttentionItem` says since when a run waits: `AtMS` can be hours earlier. A run of `WorkflowGetRun` and of the list of runs that wait has it as well. `WaitingFor` of `AttentionCounts` counts for what the runs wait: an approval, an answer of a person, another signal, or nobody can tell, which may need a person. Both are empty when the service cannot tell, which is not 0.
- `FilledHeaders` of `ApprovalDetail` names the headers whose value the run fills.
- `Reason` of `CapturePage` says why a run has no recording. `Status` and `DetailCode` of `HandledFailures` are about the answer that caused the first failure.

### Workflows: operations that say why they refused

- `cases.note@2`, `mail.quarantine@2`, `adapter.disable@3` and `adapter.enable@3` name why they refused, for example `case_not_found`, `message_changed` or `access_denied`. `cases.note@2` does not write to a merged case: it fails with `case_merged`. `mail.quarantine@2` also needs `mailsec.get` on the key of the workflow. `cases.note@2` needs the extension grant `ext-cases/add_case_note`. The catalog also has the operators `and_then` and `or_else`, which stop at the first side that decides. They replace `and` and `or`, which are gone from it.
- A package that an earlier catalog built keeps running. `DetailCode` can be `identity_denied`: the key of the workflow lacks a permission that the step needs, or the organization is on hold.

### Workflows: publish a package to other organizations with a user API key

- `Publish` and `WorkflowCreateUpload` with `targets` other than your own organization work with a user API key. They sent a token of your organization alone, and the service refused it. They now send the token of a call about many organizations, so one package can go to 2,048 of them. A client with a list of `Permissions` needs `workflow.set` in it, as before. This needs a workflow service of generation 6; an earlier one still refuses the call.
- An empty list of `Permissions` is no longer sent when a token is requested. It is no limit, as before.
- A client that you give a `JWT` and no `APIKey` uses that JWT for every Workflows call, also when the environment or the credentials file has an API key. Before, the calls went out with a token of that key, which can be another person's. When the JWT expires, the calls fail with `denied` and `Status` 401: create the client again with a new one, or give it your `APIKey`.
- `NewClient` keeps `Permissions`, `URL`, `JWTURL` and `JWTExpiryTime` that you give it when the key comes from a credentials file. Before, it dropped them, so a client that you limited with `Permissions` got a token without that limit.

### Workflows: `Publish` waits when the service has no room for another build

- `Publish` sends the same request again, with the same key, for up to 12 minutes or until the deadline of the context. The time to send the files does not count. Before, it ended with an error at once. The same goes for a refusal because of too many requests (`Status` 429) that says when to come back. When the service took nothing all the time, `Message` of the error says which idempotency key to use for the next try. To publish many packages, publish at most 8 at the same time.
- An upload that expires before the build is taken ends with the code `upload_expired`. Before, it was `context.DeadlineExceeded`.
- A refusal because of the limit of requests says that in `Message`.
- Many calls of `Publish` at once stay within the hourly limit for reads. A build is polled every second at first, and less often the longer it takes, up to every 15 to 19 seconds. Before, it was every 5 seconds. After a 429, the wait goes on when the service says so. When the deadline comes all the same, the code is `unavailable` as before, and `Message` and `Reason` name the limit. The build may still be running: do not publish it again, go on with `WorkflowGetBuild`.

### Workflows: look at and stop many organizations

These need a workflow service of generation 4. An organization in an older region is unknown with `NOT_SUPPORTED`: it may have workflows, and nobody read or stopped them. With `NOT_OPEN` Workflows is not open in its region.

- `WorkflowFleetAttention` and `WorkflowFleetAttentionPages` list the runs that failed, wait for a person or have an unclear outcome, in every organization that you can read. `About` of an item is what its run is about: its subject, sensor, detection and case. When the region of an organization does not answer, the `Pages` call asks for the page again, and `Unknown` names the organizations that stay silent.
- `Order` of `WorkflowFleetAttentionRequest` puts the wait that ends first at the top (`WorkflowFleetEndsFirst`), and `ByWorkflow` lists one row for each workflow that failed in an organization, with the number of failed runs. `Incomplete` names the organizations that have more runs than such a list reads.
- `CountKinds` says whose numbers the first page has. `Failed`, `Waiting` and `Unclear` of `WorkflowFleetAttentionTotals` and of `Orgs` are pointers: nil means that nobody counted, which is not 0.
- `WorkflowFleetStop` ends the runs of a workflow, of one version of it or of everything in many organizations, and refuses new ones until `WorkflowFleetLift`. Both have `DryRun`. Read the result of each organization: when `MaybeDone` says that nobody knows, send the same request again. Nothing is done twice.
- A stop takes nothing back: hosts that a workflow isolated stay isolated until someone reconnects them. `WorkflowFleetStopChanges` and `WorkflowFleetStopChangesPages` list what stays behind, the isolated hosts first, before a stop or after it.
- The first page of `WorkflowFleetAttention`, `WorkflowFleetActivations` and `WorkflowFleetStopChanges` says which organizations the list is about (`WorkflowFleetReach`): `Asked` is how many, `NotAllowed` those that are left out because you lack the permission, at most 1,000, and `NotAllowedCount` the number of all of them. With `Asked` 0 an empty list says nothing about any organization. An older service leaves `Asked` nil: it cannot tell.
- `RunChange.HostIsolated` marks a host that a run left isolated, `ChangeCounts.HostsIsolated` counts them, and `ListRunChangesRequest.HostsIsolated` lists only these.
- `WorkflowFleetActivations` lists an organization where Workflows is not open as `unknown` with `NOT_OPEN`. Before, it was missing.
- `WorkflowFleetRequest.Health` adds `LastRunMS`, `LastState` and `OpenAlerts` to each activation. `HealthWithheld` says that you lack the permission for them. An activation also has `Stop`, `StaleReference`, `DisabledBecause` and `ExpiredAtMS`.
- `ParseWorkflowPolicy` and `WorkflowRollback` refuse a setting that could never have an effect, and the error says what it needs: reminders, an escalation or an approval channel without approvals, reminder times that do not rise, approvers of an escalation without `approvers`, an entry of `approvers` twice in other letters, AI agents without `limits.ai_tokens`, and `ai_max_budget_usd` and `ai_max_steps`. The service refuses the same ones. A policy that is stored already can still be read.

### Workflows: decide what waits after the service was restored from a backup

Most writes of a run from before a restore wait for a decision, because they may have been done already in the time that the backup does not have. The comment of `WorkflowFleetHeldActions` says which ones do not wait, and what an empty list does not say. An organization in a region that cannot tell yet is unknown with `NOT_SUPPORTED`.

- `WorkflowFleetHeldActions` and `WorkflowFleetHeldActionsPages` list the actions that wait, in many organizations. Those that would reconnect an isolated host come first: the host stays isolated until somebody decides.
- `WorkflowDecideHeldAction` sends or drops one of them, and `WorkflowFleetDecideHeld` many, with `DryRun`. An action that is sent may happen a second time. Read the result of each organization: when `MaybeDone` says that nobody knows, send the same request again. Nothing is done twice. `AuditMissing` says that the audit log of the organization may not have the entry about the decision: the same request writes what is missing.
- A drop of many is final for every held action that it covers: a later send of everything does not bring it back. With the next workflow service, `AlreadyDropped` of a result says how many a send leaves out for that reason. It is nil when the service did not count them, which is not 0.
- With the next workflow service, a second event `workflow_restored`, without `Count`, says what the restore means for what an organization had forbidden. `HealthEventBody.StillForbidden` names what had been allowed again after the backup and is forbidden once more, with how to allow it again (`AllowAgain`). `ForbiddenKnownUntilMS` is until when that is known. `TablesBehind` names the tables whose records are not those from before the failure, and `TablesNotCompared` those of which nobody can say it.
- `Restored` of `Run` and `ApprovalDetail` says that a run is from before a restore, and which time the backup does not have. `RestoreHold` of `Job` says until when its action waits.

### Workflows: warnings about a policy that was written

- `Warnings` of `HiveResp`, of a `BatchResponse` and of `SyncPushReport` say what has no effect in a workflow policy that was written, for example a channel that does not exist. Each has a `Code`, a `Field` and a `Message`, and in the report of a push also the hive, the key and the operation. The write succeeded: a warning is never an error, and `IsPartial` stays false. Codes may be added, so show the `Message` of one that you do not know. No warnings does not prove that a channel exists: the service could not always look, and an older one has none. With this field a `HiveResp` can no longer be compared with `==` or be the key of a map: compare its `Guid` or `Name`.
- `SyncPushWithReport` has them with and without `ContinuePastRefusedRecords`, also when the push failed after the write. `SyncPush` cannot return them.

### Workflows: find a run by its subject, and see what it changed

These need a workflow service of generation 4. An older region says that it does not support them yet.

- `ListRunsRequest.Find` finds runs by their subject or a word of it, or by a whole host name, sensor ID, key, detection ID, case number, rule or person. `FindIn` looks in one of them only. `RunPage.ChangesNotSearched` says that a search for a host or a case did not look at what the runs changed, because that needs `workflow.approve`: an empty list then does not mean that no run changed it. An older service leaves it out. `Run.About` is what a run is about: its subject, sensor, detection and case.
- `WorkflowListRunChanges` and `WorkflowListRunChangesPages` list what a run and its child runs changed, what nobody knows about, and what will be undone. They need `workflow.run.get`, and `workflow.approve` to see the targets.
- `ChangeCounts.AtLeast` says that the service stopped counting early: there may be more of each than the numbers say, also where one is 0. Read every page then, also after one that is empty but has a cursor.
- `MonitorStatus.Message` says what became of the last message about a workflow: `waiting`, `sent`, `not_sent` or `unconfirmed`. `RunID` is the run to open, which can be a child run and so of another workflow, and `StepID` the step in it. An alert without `RunID` is about no run, or about several. A health event has the step (`At`), the action (`EffectID`), what is still to be undone (`ObligationID`) and the run at the top (`TopRunID`).
- `HealthEventBody.Workflows` and `RebuildByMS` belong to the event `workflow_rebuild_required`: the workflows that stop then, at most 100, unless you build and release them again. `Count` is how many there are, and 1,000 means that many or more.
- A hit of `cases.find_by_entity@1` is the case that is left when a case was merged, with the numbers of the merged ones in `MergedFrom`. `Merged` marks a merged case that no other case is left of.
- `ApprovalDetail.Reason` is why the workflow asks, and `Deciders` who may decide. The text can hold data of an event: escape it before you print it to a terminal.
- `Policy.Approvers` says who may decide the approvals of a workflow. It is a live control: a rollback keeps the current list. `Monitor` has a channel, reminders and an escalation for approvals, and `Questions`, the signals whose waits send a message.
- `Profile.Agents` and `Capabilities.Asks` are the questions of a workflow to the AI agents of the organization. `ParseWorkflowPolicy` takes `AIAgents` with `Limits.AITokens`, without `AIMaxSteps` and `AIMaxBudgetUsd`, and any name that an AI agent can have.
- `Event.Ask` is a question to an AI that the event closes: its agent, model and tokens, also when it failed. A question that is asked again is on one event each time. `Job.Ask` is only the last one of the job's current step. `Estimated` says that the tokens are the most it can have used.
- `RunChange.MakerUnknown` says that a change is there, but that the reply to its request was lost, so nobody knows whether this run made it. `Changed` of `CaseMergeResult` and `CaseEntityResult` is a pointer now, and nil then.
- `PolicyComparison` keeps every value of `Limits.AITokens`: the platform has no default for it. So the digest of a policy with 1000000 is another than before.
- **`approvers` needs a version of this SDK from commit `8ffd262` or later.** Nothing removes a policy field that the SDK does not know any more. `WorkflowRollbackPolicy` refuses a current policy with such a field, names it and says to update. Before, it left the field out without a word: with a commit before `8ffd262`, a policy that you build with it and write loses `approvers`, and then everybody who holds `workflow.approve` may decide. `WorkflowRollback` always refused it, and its error names the field now, as those of `WorkflowGetPolicy` and `WorkflowGetCandidate` do.
- `WorkflowPutTable`, `WorkflowPutSharedConnection` and `WorkflowPutLibraryItem` refuse to replace a record that has a field which this version does not know. A write without `usrMtd` sends no metadata, so the service keeps all of it. With `usrMtd`, these and `WorkflowPutCandidate` send the stored `UIActions` back when yours are nil (an empty list removes them), and refuse when the stored metadata has a field which this version does not know.
- `WorkflowLaterFieldsError` is the error of these refusals. `Fields` has the paths of the fields that this version does not know, so a program can show its own advice.
- `Stop` of `ActivationStatus`, `FleetActivation` and `Release` says that somebody stopped the workflow, who and why. `State` is then `revoked`: read `Stop` first.

### Workflows: child runs, the longest wait first, and why something is blocked, disabled or closed

- `ListRunsRequest.ParentRunID` lists the runs that one run started, and goes with no other filter. A page can be empty and still have a cursor: `WorkflowListRunsPages` follows them. `RunPage.NotKept` counts, for its own page, the child runs whose record is no longer kept. The reason `HISTORY_GONE` means that the list of child runs is no longer available. It can come on a later page: the runs before it are not the whole list then.
- `ListRunsRequest.Order` sorts the runs that wait for a person by when their wait began: `wait_oldest` or `wait_newest`, both with `State: "needs_person"` and `TopLevel: true`. `Run.WaitingSinceMS` then says since when, and `RunPage.Incomplete` that more runs wait than the service sorts.
- `StaleReference` of `ActivationStatus`, `FleetActivation` and `Release` names the record that changed since a blocked release was prepared. `DisabledBecause` and `ExpiredAtMS` of the first two say whether somebody turned a policy off or it expired.
- `Job.EndedMS`. For a request to another service whose outcome is not known, `Job.Address` is the path and query that went out. It needs `workflow.approve`: without it the job has `AddressWithheld`. `AddressOmitted` means that the page was full: read it with `Limit: 1`.
- `GraphNode.ChildRuns` says how many runs a step started. `RunGraph.Incomplete` means that every count is at least what it says, because the oldest history of the run is no longer kept.
- `WorkflowGetApproval` says why an approval no longer waits, in `WorkflowError.Reason`: `APPROVAL_DECIDED`, `APPROVAL_EXPIRED`, `RUN_CANCELLED` or `RUN_ENDED`. `denied` without a reason can also be a missing permission.

### Sync: a refused record names its code once

- `SyncPushReport.Summary` no longer repeats the code at the end of the message when it already says `refused (CODE)`.

### Workflows: every value of an approval

- `WorkflowGetApproval` returns the approval of an action whose `Fields` hold lists or objects, such as an outside request, a change of sensor tags, or a case update with tags. It failed with `invalid_response` before. `ApprovalDetail.Fields` can now have any JSON value, not only texts, numbers, booleans and nil.

### Workflows: what a run waits for

- `ListRunsRequest.WaitsFor` lists only the runs that wait for a person with one of these: `approval`, `signal`, or `outcome` (of an action that nobody knows). `WaitCounts` adds how many runs wait for each kind, in `RunPage.WaitCounts`. Both need `State: "needs_person"` with `TopLevel: true`. `WorkflowListRunsPages` asks for the counts with the first page only, and only that page has them. `Incomplete` means at least that many, also with 0. `RunPage.WaitCounts` is nil when the service could not count.
- `Run.WaitsFor` says what a run waits for. `unknown` stands for an approval or a signal when the service does not know which.
- `Health.BlockingChild` names the child workflow that keeps the release from running.
- When a region's service is older than a field of the request, `WorkflowError.Message` says `this region does not support waits_for yet`, with the name of the field.
- `ListRunsRequest` has a list now, so two of them can no longer be compared with `==`.

### Workflows: go on after a failed step

A flow can catch a step that failed (`except Failed`). These need a workflow service of generation 3.

- `ListRunsRequest.HandledFailures` lists the runs that ended without failing after a handler took over.
- The suite assertion `handled` checks the reason that a handler got, and `CaughtFailure` is what the handler reads.
- New optional fields, absent when they do not apply or when the service is older:
  - `Run.EndsAs`: the end that a run will have while it is `cancelling` or `needs_resolution`.
  - `Run.HandledFailures`: how many, and the step and reason of the first. `GraphNode.HandledFailures`: the number for each reason.
  - `Event`, `Step`, `Trace` and `StepSide`: `Failure`, the reason that the handler got. `HealthEventBody`: `FailedStep`.
  - `Health`: `HandledFailuresLastHour`, `HandledFailuresLastDay` and `FailureAlertConfigured`, which says whether anybody is told when a run fails.
  - `FailedInput`: `Reason`, why the input that an approval depends on failed.
- When nobody knows whether an action happened, `WorkflowReconcileRun` takes the answer of a person to it. The outcome `not_applied` fails the step, and a handler takes over. `applied` goes on, with the fields that the flow reads in `ReconcileRunRequest.Answer`. `Job.AnswerFields` lists these fields with their schemas. `ReconcileRunRequest.Note` adds a note. The permissions are the same as before.
- `Job.Finding`, `Event.Finding` and `Run.Findings` say who found what. In a suite, `ByPerson` on a fake result says that the answer came from a person.
- `TriggerEnv.LateMS` and `CaseTrigger.LateMS`: how many milliseconds later than its rule asked, or than the time of its schedule, the run began. A flow reads it as `trigger["late_ms"]`, and 0 when it was on time.
- `Run.LateMS` is the same number on the run. The policy control `Policy.MaxStartDelaySeconds` says how late a run may still begin after the service was away. It is a pointer: 0 means never late, and nil the default of 7200. A rollback keeps the live value, like the other live controls.
- `ParseWorkflowPolicy` follows the rules that the service has today, and no longer refuses policies that it accepts:
  - `Capture.Fields` takes any member name, such as `create.json.webUrl` or `input.user.displayName`, unless it names a credential, headers or a body. The rule of `InspectFields` stays narrower.
  - A monitor may have any one of its settings alone, also `Approvals`, `BacklogRuns`, `QueueDepth` or `LagSeconds`.
  - `MaxActive` goes up to 50000, and `MaxStartsPerHour` and `Monitor.VolumePerHour` up to 1000000. `InspectStepValues` needs no `InspectFields`.
- `ParseWorkflowCandidate` refuses a profile `config` that uses the name of a newer policy field, such as `queue` or `keep_releases`, as the service does. The names of removed fields, such as `require_tests`, are free again.
- `ListRunsRequest` with `State: "failed_any"` and `TopLevel: true` lists the runs that the failure counts of `Health` count. `FailedFromMS` and `FailedUntilMS` are a range of the time of the failure. A run with an action whose outcome nobody knows has not failed: `State: "needs_person"` lists it.
- `State: "needs_person"` with `TopLevel: true` lists the top-level runs that wait for a person now: for an approval, a signal or the outcome of an action, also in a child run. A page can be short or empty and still have a `Cursor`.
- `Job.Resend` says when the service sends an `http.send@1` again that was answered with 429, and how often it was sent. The step fails with `rate_limited` only when its time is over.
- A flow can ask a read again until its answer is ready (`w.poll`). While such a step waits, its job is `ready` with the reason `not_ready`, `Job.NextCheckMS` says when it asks again, and `Job.At.Attempt` is the number of that check, up to 1000. A step whose time passed ends with `not_ready`, or with `unknown` when nothing answered. In a suite, `At.Attempt` of a read is the check that got the answer.
- New reason `NEWER_ENGINE` (`unavailable`, retryable): a newer engine than the one that the region runs now wrote the state of the run. Nothing was done: try again once the region runs that engine again.
- `Monitor.Approvals` sends a message to the policy's channel when a run starts to wait for a person's approval.
- `CaseReport.Steps` has the new type `CaseStep`, with `Branch`, `Failure` and `Message`. **Breaking** for code that names the element type `Step`.
- More optional fields: `GraphNode.DueMS`, `ActivationStatus.RebuildRequired` and `RebuildByMS`, and `ReleaseSummary.Lift` and `BlockingChild`. `Job.ChildWorkflow`, `ApprovalExpiresAtMS` and `Voted` (nil when it is not known whether the caller voted), `GraphNode.ChildWorkflows`, and `Workflow`, `Operation`, `TargetLabel` and `TargetSensor` of an `Obligation`. `Location.Added` marks a step that the compiler added: it says nothing unless `SourceMap.AddedKnown` is true.

### Workflows: answers from outside, calls to other services, and restart of a cloud adapter

The new operations and routes need a workflow service of generation 3.

- `WorkflowAnswer` answers a waiting run by the name that it bound, such as `ticket` and `SEC-42`. `WorkflowSendAnswer` does the same for a service without a LimaCharlie key: it signs the answer with the policy's webhook secret (`WorkflowAnswerWebhook` takes a signed request as it is).
- **Breaking:** `SignalRunRequest.At` is a pointer, and `JobID`, `At` and `ExpectedRevision` are optional: set all three, or none to give the value to the run's next wait for the name. In your code, change `At: wf.Occurrence{...}` to `At: &wf.Occurrence{...}`.
- `Receipt.Kept` says that no step waits for the answer or signal yet, and that the run keeps it. The new reasons are `NO_SUCH_WAIT` and `TOO_MANY_WAITING`.
- `GetCloudAdapterLease` and `RestartCloudAdapter` show who runs a cloud adapter, and restart it without disabling it. A restart is never repeated after an attempt that may have worked: the error then matches `ErrRestartOutcomeUnknown`.
- `Feedback().CreateChannel` and `Feedback().UpdateChannel` set whether a channel accepts messages whose text the author of a workflow wrote (`FeedbackChannel.AllowWorkflowText`, for `notify.person@2`). An update keeps the settings that this version does not know.
- The catalog has `http.get@1`, `http.send@1`, `adapter.restart@1`, `cases.update@2`, `mail.message@2` (which answers `Found: false` for an email that is not there) and `notify.person@2`, with their models. `WorkflowSharedConnection` has `IdempotencyHeader`.
- New optional fields, absent when they are not known or not visible to the caller:
  - `Lift`: what brings a blocked release back (`approve`, `save` or `release`), in the status, release and fleet answers.
  - `Job` and `Event`: `Call` (the request to an outside service), `DecidedBy`, `DeniedAt`, `DeniedRunID` and `DetailCode`. `Job`: `ReferenceKinds`.
  - `ReviewTarget`: `CanDeny` and `HttpCalls`. `ApprovalDetail`: `FieldsWithheld`. `Health`: `OwnWritesSkippedLastHour` and `UnmatchedAnswersLastHour`. A release history page: `Withheld`.
  - `ApprovalDetail` and `PendingApproval`: `TargetSensor`, the ID of the sensor that an action goes to and the host name that it had when the approval was asked for. A sensor chooses its own name, so show it beside the ID. `PendingApproval.RunID` is the child run with which to decide the approval, and `Run.MoreApprovals` says that the run may wait for more than are listed.
  - `HttpEndpoint` (`ReviewTarget.HttpCalls`): `TokenHost`, and `Headers` and `Query` of a call that a step makes, or in `CodeChooses` what the code of an activity chooses. An empty `HttpCalls` says that the release makes no such call, and nil that they were not recorded.
- The catalog has `sensor.list@2`, whose pages hold only sensors that match, the limit `suite_activities` (how many activities a build may start for the whole suite) and `Handlers`, the exceptions that a flow may catch.

### New permissions: cloud adapter lease and restart, answers to a run

- `GetCloudAdapterLease` needs `cloudsensor.get.mtd`. `RestartCloudAdapter` needs `cloudsensor.get.mtd` and `cloudsensor.set.mtd`.
- `WorkflowAnswer` needs `workflow.run.get` and `workflow.exec`, like `WorkflowSignalRun`.
- No existing call needs a new permission.

### Workflows: operations that read and change sensors, cases and detections, and names of people

- The catalog has new operations: sensors (`sensor.get@2`, `sensor.list@1`, `sensor.count@1`, `sensor.isolate@1`, `sensor.rejoin@1`, `sensor.tag@1`), cases (`cases.get@1`, `cases.update@1`, `cases.notes@1`, `cases.note@1`, `cases.link@1`, `cases.note_receipt@1`), `detection.get@1`, `event.around@1`, `search.query@1`, `lookup.get@1`, `ioc.prevalence@1`, `notify.person@1` and `adapter.list@1`, with their models.
- `AdapterOperation` has `Description`, `Permissions` (what the workflow's key needs), `Refusals` (the reasons for which the operation refuses) and `ApprovalArgs`. **Breaking:** it has slices, so two values can no longer be compared with `==`.
- Results can have longer names and tags than an input may have: the service limits what it stores in characters, and an input has a limit in bytes. `AdapterItem.Name` has up to 1450 bytes.
- `WorkflowPreviewRevocation` takes the selector `table` with the GUID of a `workflow_table` record, and says which releases use it.
- `RunEnv` is what a flow reads as `w.run_id` and `w.org`; `Case.Run` sets it for a suite case. A suite case can also have an observation `table_change`: something else than the run changes or deletes a record at a given time.
- New optional fields, absent when they are not known or not visible to the caller:
  - `AuthorLabel`, `ReviewerLabel`, `StartedByLabel` and `ActorLabel`: a readable name next to the ID of a user, for display only. API keys have none.
  - `Run`: `ParentRunID`, `StartedBy` and `Rule`. `Replay`: `WaitingSinceMS`, `Reason` and `WaitedMS`. `ApprovalDetail`: `Approvers`.
  - `BuildReport`: `Passed`, `Failed` and `NotDecided`. `CaseReport`: `ExpectedState`. `Location`: `Description`, the first docstring line of the step's function.
  - `ReviewTarget`: `ConstantTags` and `DynamicTags`, the sensor tags that the workflow writes. `WorkflowFleetActivation`: `RebuildRequired` and `RebuildByMS`.
  - `ScheduleStatus`: `Cron` and `Timezone`. `RevocationMatch`: `ReleasedMS` and `Revision`.

### Workflows: why a replay differs, where your code failed, and health of the last day

- `Comparison` has `Divergence` and `Missing`. For a `different` replay, `Divergence` says how the recorded run and the new version each ended the first step that differs, with the values that `capture_fields` select. `Missing` names what an `incomplete` replay lacks.
- `Job.Failure` has the `ExceptionType` and your own lines that led to it (`Frames`). `Job.NextCheckMS` says when the service next looks up an unknown outcome.
- `ListRunsRequest` has `FromMS` and `UntilMS`. `GetStepIoRequest` has `StepID`, for another step of the same job, and the answer has the `Path` of the job. An answer about another step than the requested one is refused, and so are values that do not name their step. The reason `not_evaluated` means that the step has no value there.
- `Health` has the numbers of the last day, `Triggers` (what can start the workflow now), `RecentRuns` (in a list with `ListHealthRequest.RecentRuns`) and `RebuildRequired`, with `RebuildByMS` when the workflow still runs until that time.
- New reason `ENGINE_OLDER_THAN_PACKAGE` (`unavailable`, retryable): the region runs an older engine than the one that built the package, for example after a rollback. Nothing has to be rebuilt; the same request works again later.
- New reason `CHILD_PACKAGE_MISSING` (`denied`, field `children.<alias>`): your organization, or a target of the build, does not have the package that the lock pins for a child. Publish the child there first.
- `Release` has `Reviews`, `SubmittedMS` and `Connections`. The release history has `Reviewer` and `Review`. A `Starter` has `Title`, `Category` and `Uses`.
- The new fields are optional and need no new permission. An absent one is not known or not visible to the caller.

### Sync: a workflow policy that names a rule by its short name

- `SyncPush` no longer writes a `workflow_policy` record again on every run when its `dr_rules` name a rule without the namespace, such as `my-rule`. The API stores the full name `general.my-rule`, and sync now compares both as the same rule. Both forms stay valid in a configuration.
- `MockServer` stores the full name, like the API.

### Sync: records that the API stores in another form than they are written

- `SyncPush` no longer writes these records again, and no longer reports them as changed, on every run (a dry run neither):
  - `lookup`: a lookup with only `lookup_data`, or one written as `newline_content` or `yaml_content`.
  - `cloud_sensor`: a sensor that leaves settings out, for which the API stores an empty value, `0` or `false`; one with the identity of another organization, which the API replaces; and Google Cloud credentials with spaces or line breaks around them.
  - `dr-general`, `dr-managed` and `dr-service`: a rule whose `acl_scopes` have capitals, spaces or duplicates, and one to which the API added a `pivot_stamp`.
  - `ai_memory`: a record that names only some of the stored memories, or removes one with `null`. The API merges such a write, so the memories that it does not name stay.
- What sync sends has not changed: it is the record as you wrote it.
- A rule with `*` in its `acl_scopes` and without the right `acl_scopes_author` is still written on every run. The write is what makes the key of the sync the one that `*` stands for.

### Sync: organizations without outputs

- `Outputs` returns an empty map for an organization that has no outputs. Before, it returned `ErrorResourceNotFound`. Because of that, `SyncPush` could not add the first output to an organization, and `SyncFetch` with `SyncOutputs` failed for one that had none. A refusal, such as a missing `output.list` permission, is still an error. If your code matched `ErrorResourceNotFound` to detect "no outputs", check for an empty map instead.
- `MockServer` answers a list of outputs like the API: with an empty object when there are none.

### Workflows: a push activates child workflows before their parents

- `SyncPush` writes the `workflow_policy` record of a child workflow before the record of the workflow that starts it. The order used to be by name only. If the parent's name sorted first and both were new, the API refused the parent with `CHILD_NOT_READY`, and a push that stops at the first refusal never reached the child. The children are read from the `workflow` records in the same configuration. A configuration that has the policies without the `workflow` records is still applied by name.

### Workflows: later services keep working, and lists say why

- An answer with a field that this version does not know is accepted, and the result of the call does not have that field. Earlier versions of this SDK refuse the whole answer with `invalid_response`, so upgrade: the fields below are the first that they refuse. Everything else is checked as before (required fields, types, limits, repeated keys). A release whose policy or bindings have an unknown field is still refused, because a person approves them, and so is a package manifest, because its digest covers every field. Requests and stored records stay strict.
- `WithWorkflowAnswers` shows the caller each accepted answer as the service sent it, with the paths of the fields that this version does not know. They are not checked, and never decide anything in this SDK.
- A value that this version does not know in a list of values, such as a reason, a state or a kind of alert or trigger, no longer refuses the whole answer: it is passed on as text. So a `switch` on such a field needs a `default`. A release's policy and bindings and a package manifest still refuse it, and so does everything that you send. When you wait for a publication, a build state that is not known counts as still running. For an error code that is not known you get the code of the HTTP status, with the service's `Reason`, `Field` and `Message`.
- `workflow.ProjectAnswer` and `workflow.DecodeAnswer` read an answer in this way.
- `WorkflowError.UnknownFields` names the fields of a refusal that this version does not know, never their values. **Breaking:** it is a slice, so two `WorkflowError` values can no longer be compared with `==` or used as a map key. Compare `Code` and `Reason`.
- `WorkflowFleetActivation` has `Profile`, `ProfileSHA256`, `PolicySHA256` and `BlockingChild`. `PolicySHA256` is equal for two orgs whose policies grant the same. It is for comparison only: a difference never means that a write is needed.
- `ApprovalDetail` has `FailedInputs`: the steps that ended without a value, and whether the action uses them. `InputsChecked` says that the service looked.
- `Job` has `Failure` (one sentence, the file and line, the number of items) and `BlockingChild`.
- `Run` has `StartedMS`, `EndedMS`, `FailedStep`, `Attempts` and, in `WorkflowListRuns` for a caller with `workflow.approve`, `PendingApprovals`.
- `ReleaseSummary` has `GrantChanges`: how many grants a release adds and removes against the release used last.
- `Health` has `AlertDetails` and, for a caller with `workflow_policy.get`, `MonitorConfigured`. An authoring `Starter` has `Purpose` and `Prerequisites`.
- All of these are optional. An absent one is not known or not visible to the caller; it never means zero or no.

### Workflows: see what a revocation stops, and list revocations and replays

- `WorkflowPreviewRevocation` shows which releases and unfinished runs a revocation would stop, also through a pinned child workflow, and the `Generation` to send with it. It changes nothing. With the selector `connection` it shows what uses a `workflow_connection` record, and `Generation` is empty: no revocation names a connection. It needs `workflow.revoke`, as `WorkflowRevoke` does.
- `WorkflowListRevocations` returns the revocations in force with who revoked, when and why. It needs `workflow.revoke`.
- `WorkflowRevoke` and `WorkflowClearRevocation` refuse a `Reason` over 256 bytes before sending it. The service has always refused one.
- `WorkflowListReplays` returns the replays that the same user or API key created, newest first, while `WorkflowGetReplay` would show them. It needs `workflow.get` and `workflow.evidence.get`, as `WorkflowGetReplay` does. Each of the three has a `Pages` variant.
- `Health` has `CountedSinceMS`: the start of the time that its numbers of the last hour cover, now the previous full clock hour and the current one. Earlier versions of this SDK refuse an answer that has it with `invalid_response`, so upgrade.

### Workflows: a lost answer no longer ends the wait for a build

- `Publish` asks again when a poll of the build gets no answer, a 408, a 429 or a 5xx, with backoff until the context's deadline (or 45 minutes). Before, one lost answer ended it with an error although the build went on. One poll takes at most 15 seconds. The requests that upload and start the build are never repeated.
- When the deadline passes and the last polls got no answer, the error is a `WorkflowError` with the code `unavailable` that names the build ID. It still matches `context.DeadlineExceeded`, and the last known build is returned with it, as before.
- When the service that issues tokens does not answer, a workflow request fails with the code `unavailable`. Before, it was `authentication_failed`.
- A `BeforeDecode` hook that uses up the 15 seconds of a poll no longer ends the wait: the poll is repeated. A refusal whose body is cut ends it at once, and any read reports it with the code of its status, such as `denied`.
- `errors.Unwrap` of a `WorkflowError` gives only an error of the context or `io.ErrUnexpectedEOF`, never the transport's own error.

### Workflows: find the step that failed

- `WorkflowListJobs` and `WorkflowListJobsPages` accept a `State`, for example `failed`, and return only the jobs in that state, looked for in the whole run. A page can then be short or empty and still have a `Cursor`: only a page without one is the last. `WorkflowListJobsPages` follows them all.
- `Job.ChildRunID` is the ID of the child run that the job's step started, and `GraphNode.ChildRunIds` has up to 5 of them.
- An upload URL with a space or a character that is not ASCII is refused, also in its query.

### Workflows: publishing needs no upload settings

- `Publish` and `UploadWorkflowBlobs` no longer need `WORKFLOWS_UPLOAD_ORIGIN` and `WORKFLOWS_UPLOAD_BUCKET`. The API answers with signed URLs, and only `https://storage.googleapis.com` is accepted. Before, every upload was refused when the variables were not set.
- When they are set, the variables narrow what is accepted: `WORKFLOWS_UPLOAD_BUCKET` allows only that bucket. `WORKFLOWS_UPLOAD_ORIGIN` can no longer name another host. `WORKFLOWS_LOCAL_UPLOAD_ORIGIN`, for a local stack, works as before.
- A sync push report says that the expiry of a refused record is in the past, with the code `INVALID_EXPIRY_TIME`. Before, the code was `INVALID` and the message held only the raw codes.

### Workflows: a refusal says why and which field is wrong

- `WorkflowError` has a `Message`, and its text ends with it: `workflow: invalid (HTTP 400): queue.ttl_seconds must be a whole number from 300 to 604800`. Before, only the code was shown. It never holds a value that was sent: the text of an older service that may hold one is dropped.
- A refused start, signal, decision, review, revocation, run control or read says why too: `workflow: budget_exceeded LIMIT_REACHED (HTTP 429): max_starts_per_hour is reached: the policy allows 100 runs an hour`. The service may send reasons that the contract of this version does not list, so do not treat `Reason` as a closed list. A missing permission is named in `Message`.
- A record refused by the record store's own rules now has the code `invalid`. Before, it was `invalid_response`.
- A record refused because its expiry is in the past says so. Before, the message was the bare code `INVALID_EXPIRY_TIME`.
- The `workflow` package follows the current contract: `wf.Error` has a `Message`, and there are models for a connection, a library and the metadata of a record (`WorkflowConnection`, `WorkflowLibrary`, `SuiteReference`, `RecordAction`, `RecordMetadata`).
- A sync push already reports the same text and field: see `SyncRefusedRecord`. It relays the service's text, and an older service may repeat a value of the record there.

### Sync push and Hive updates keep `ui_actions`

- A sync push whose configuration does not mention a record's `ui_actions` now leaves the stored ones alone. Since sync started comparing `ui_actions`, such a push removed them, for example from `ai_agent`, `ai_skill` and `playbook` records in a configuration exported by an older version. `ui_actions: []` removes them. An exported configuration leaves `ui_actions` out when a record has none, so pushing it back does not remove buttons added since; write `ui_actions: []` for that.
- `HiveClient.Update` keeps the stored `ui_actions` when `HiveArgs.UIActions` is nil, and removes them when it is an empty list. `UpdateTx` writes the ones of the record its function returns. Before, both removed them.
- `Add` and the batch methods write exactly what they are given: without `ui_actions`, they remove the stored ones.

### Hive writes send back only the etag

- `HiveClient.Update` with `Data` now sends the etag it read as the write's condition, as an update of the metadata alone already did. Before, it sent the whole `sys_mtd`, which the service ignores, so a change made by someone else between the read and the write was overwritten.
- **This applies to every hive:** `Update` now fails with `ETAG_MISMATCH` when the record changes between its read and its write, for example when two processes update it at the same time. Before, the last write won. Use `UpdateTx` to retry on the new version. A caller whose access scope doesn't cover a record reads a redacted etag, so its `Update` of that record is refused too.
- `HiveBatch.SetRecord` and `SetRecordMtd` send only the etag of the `SysMtd` they are given. The service sets the other fields itself, and the Workflows hives refuse a batch entry with a write version. `Execute` returns an error for an entry with a write version and no etag, instead of sending an unconditional write.

### Workflows keyed starts, tables, rollback and fleet (experimental, breaking)

- `WorkflowStartRun` accepts `key`, `delay_seconds`, `start_at_ms` and `flush`. `delay_seconds` and `start_at_ms` cannot be combined. Receipts carry `outcome` (`started`, `queued` or `pending`) and the key.
- Webhook signature v2. `WorkflowWebhookSignature` now takes a `WorkflowWebhookKeyed` and signs `v2.<ts>.<oid>.<len(workflow)>:<workflow>.<len(id)>:<id>.<len(key)>:<key>.<delay>.<flush>.<body>` (byte lengths in decimal, an absent key as `0:`, delay 0 and flush 0 when absent), the contract's `workflow.WebhookSignedString`; v1 signatures are no longer accepted. `WorkflowSendWebhook` sends `X-Workflow-Key`, `X-Workflow-Delay` and `X-Workflow-Flush` from `WorkflowWebhookRequest.Keyed`.
- `WorkflowChangeRecords` replaces `WorkflowChangeRecord`: one call applies a batch of record operations (`workflow_policy.get` and `workflow_policy.set`).
- `WorkflowTable` is now the contract's `workflow.WorkflowTable` (fields `TtlSeconds *uint64`, `TtlFrom`, `MaxRecords`). `ttl_seconds` is optional (nil means the 7-day default; 0 means records never expire and then needs `max_records`). Table rows may leave columns out, even all of them. `RecordOp.By` is a `*float64`, so an increment by 0 can be sent.
- New reads: `WorkflowGetHealth`, `WorkflowListHealth`, `WorkflowListQueue`, `WorkflowGetPlanView`, `WorkflowGetRunGraph` (up to 512 nodes per page) and `WorkflowGetStepIo`, which needs `workflow.run.get` and `workflow.evidence.get`.
- `WorkflowListReleaseHistory` and `WorkflowRollback`: return a policy to a retained release with one policy write (the retained policy fields plus the current live controls), with no re-upload. Requires `workflow_policy.get` and `workflow_policy.set`. `WorkflowRollback` returns a `WorkflowRollbackResult`, which names the chosen release even when the write fails: retry with its `ReleaseSHA256`, not with the same `Back`.
- A refused Workflows Hive write keeps the service's reason: `WorkflowError` has the `Reason` (such as `PACKAGE_MISMATCH` or `PACKAGE_PENDING`), `Field` and `Retryable` of the refusal, and `Unknown` is set only when the write may have happened. A connection, table or library write that fails with an unclassified HTTP 400 is reported as `outcome_unknown`: the service answers it that way also when the record may have been stored.
- `WorkflowFleetActivations` and `WorkflowFleetActivationsPages`: policy activation status across every org you can read with `workflow_policy.get`, optionally narrowed to a workflow, package, org group or org list. The cursor is opaque: a page may end inside an org's policies, and may be empty while still carrying a cursor. When the region of an org a page ended inside does not answer, `WorkflowFleetActivationsPages` asks for the rest of that org again, after waits of 1, 2 and 4 seconds. If it still does not answer, the walk goes on with the other orgs and visits that org as `unknown`, after asking for it once more from where it stopped. When `maxPages`, a failed request or the end of the context stops the walk before that, `visit` gets a last page that lists the org as `unknown`, and its cursor resumes the walk. An org can be listed as `unknown` more than once. If the service never moves on, the call returns a retryable `unavailable` error; the last page's cursor resumes the walk. Leave `Limit` at its default for a walk of many orgs: with a small one, many unreachable orgs make the walk slow and use up the request quota. `visit` never gets more than `maxPages` pages. With a user API key the calls span every org of the user, not only the client's org; a client limited to `Permissions` that lack `workflow_policy.get` is refused as `denied`. An organization API key or a JWT covers the orgs it names.
- Table records hold ordinary data: a key is 1 to 256 bytes of UTF-8 without control characters (the limit was 512), the same rule as for a run key, and a string value is any UTF-8 text, with URLs and line breaks, up to 8,192 bytes per record. A column whose name says that it holds a secret (such as `password`, `api_key` or `session_id`) is refused.
- The SDK accepts an approval, a run inspection or a read sample of up to 1 MiB, plus 4 KiB for its envelope (was 128 KiB). The text of the first two may contain `[redacted]`, escapes, and a marker where a long value was cut.
- Request values are bounded as the service bounds them: signal and callback values 64 KiB (`WorkflowMaxValueBytes`), keyed start inputs 16 KiB (`WorkflowMaxKeyedInputBytes`). A webhook key that starts or ends with a space or tab is refused.
- `WorkflowListReviewQueuePages`: releases awaiting review.
- Contract update: a suite case's `CaseTrigger` takes `Rule` for a start of kind `dr`, an `Observation` of kind `subflow` gives a child call a fake result, and `ToolRequest` and `ToolResponse` carry the `preview` command's `Overlay` and `PlanPreview`. The pinned compiler moves, so a project needs a new `workflow.lock`. A `GraphNode` tells how many of its steps wait for a sandbox (`Queued`).
- Contract update: `Event.Detail` (from `WorkflowListEvents`), `Job.Detail` (from `WorkflowListJobs`) and `Report.Detail` say which value was missing or did not fit its schema when that ended a run or a case. They name places of the plan and of schemas, not values. The pinned compiler moves again: an optional field that a value passed whole to an activity lacks now stays absent instead of failing the run, so lock and build a project again to get that.
- Usage per source organization is paged: `RunUsageRequest` takes `Cursor` and `Limit` (both need `By: "source"`) and `Usage` returns `Cursor`. `WorkflowUsageBySource` follows every page and returns one `Usage` with all the sources; `WorkflowRunUsagePages` gives the pages one at a time. A request by source without a `Limit` asks for 100 sources per page, because the service bounds the size of one response. The SDK now accepts a usage response larger than 16 KiB.
- `WorkflowSearchRecords` leaves out a record that expired before the page was read, instead of refusing the whole page.
- `Publish` with a context that has no deadline stops waiting for the build after 45 minutes.
- No new permission names: every call uses permissions that already exist.
- The bundled portable contract is refreshed. Rebuild experimental package locks against the matching catalog; test suites are version 3.

### Workflows review inbox

- `WorkflowListReleases` and `WorkflowListReleasesPages` list the organization's releases in one review state: `awaiting_review` (default), `approved`, `denied` or `revoked`. You can narrow the list to one workflow. Items come newest frozen first and carry the revision that `WorkflowAddReview` expects, the author, the reviewer, the review-gate blockers and whether the caller may review. Requires `workflow.get` and `workflow_policy.get`. A page whose items do not match the requested state is refused as `invalid_response`.

### Workflows recovery

- Jobs can report a held sensor quota or ticket pair reservation. A signed-in operator can submit `release_reservation` with evidence through `WorkflowReconcileRun` to allow future separately approved changes. The original action stays unresolved.

### Workflow provider actions

- Added typed sensor quota, mail quarantine, Okta suspension and Jira synchronization inputs and results to the portable Workflows catalog. Each new write requires approval. The catalog describes operations supported by matching engine builds.
- Added validation for inconsistent host identity evidence.

### Workflows host identity lookup

- Use `entity.resolve@1` with a hostname or sensor ID and an organization
  identity with `cloudsec.get`. A ready index and a single strong match
  are required to return a host ID. The observation timestamp records the
  lookup time. Keep the event time separately for backfills.
- Rebuild experimental locks against the matching catalog and engine.

### Workflows adapter actions

- The portable contract includes `adapter.disable@1` and `adapter.enable@1`,
  with `AdapterInput` and `AdapterResult`. Each is an independent configuration
  action, requiring `cloudsensor.get.mtd` and `cloudsensor.set.mtd` plus current
  workflow grants. Users compose delays and approvals; cancellation does not
  automatically re-enable an adapter. A successful result is not a health or
  restoration-ownership receipt. Use matching engine/gateway builds, rebuild
  incompatible experimental package locks, and do not retry uncertain writes.

### Experimental Workflows v3 (breaking)

This replaces the earlier experimental Workflows entries below. Select each
hive explicitly in `SyncHives`. Writing an enabled policy is activation.
Review is optional. Removed approval payloads, preparation, reconciliation
of releases, transfers and receipt-based fleet rollout. Use `PackageSHA256`,
`ProfileSHA256` and `Publish` to render and publish complete source packages.
`Publish` accepts recipients in any order and waits for a completed build
with verification and grant delivery to the selected organizations.

Sync uses the listed etag and any advertised write version for conditional
updates across hives; a create of a `workflow` or `workflow_policy` record
also takes the versioned path. Forced removals follow writes in reverse hive
order, and a removal that finds the record already gone (`RECORD_NOT_FOUND`)
counts as done.

Hive write retries:

- Sync's conditional writes are sent once: only a 401 or 429 is retried.
  Their acknowledgement must name the record and, for a versioned write,
  carry a new etag and write version; otherwise the write fails with
  `ErrHiveWriteOutcomeUnknown`.
- `HiveBatch.Execute` sends a batch once (only a 401 or 429 is retried) when
  any `set_record` or `set_record_mtd` in it carries an etag or write version
  in `sys_mtd`. Its answers are returned as given; they are not checked.
  Other batches keep the client's usual retries.
- `HiveClient.Add` and `Update` keep the client's usual retries and return
  the acknowledgement as given. `Update` always sends the etag it read, and
  `Add` sends `HiveArgs.ETag` when set (`UpdateTx` does). When such a write
  is sent again after an attempt whose answer was lost or unreadable (any
  failure but a 401 or a 429) and the API answers `ETAG_MISMATCH`, the
  earlier attempt may have applied it: the error is
  `ErrHiveWriteOutcomeUnknown`, wrapping the API's answer. `UpdateTx`
  returns that error instead of running its transaction again.
- `UpdateTx` runs its transaction at most 16 times when another writer keeps
  changing the record, then returns the last `ETAG_MISMATCH`. It used to
  retry without a bound.

Structured gateway details (`error_code`, `reason_code`, `field`) are
available on `RESTError`, `BatchResponse` and `SyncRefusedRecord`. A push
that stops at a record the API refused returns a `*SyncRecordRefusedError`
whose `Record` names the hive, key, operation and those codes; its text and
error chain are the API error's.

The bundled contract schema bounds every policy `limits` member: counts are
at least 1 and decimal budgets positive (`"0"` and `"01"` are refused), as
Hive requires. A typed `workflow.Limits` applies Hive's whole rule when
decoding or encoding: each count from 1 to its maximum, and each decimal
budget canonical and at most 2^63-1. It used to drop a member present with a
zero value.

### New permissions for Workflows v3

- `Publish` uses `workflow.get` and `workflow.set`, including `workflow.set` in each explicit target. Activation status uses `workflow_policy.get`. Review target and review submission need only `workflow.approve` for a user or API key other than the release author.
- Current release discovery uses `workflow_policy.get`. Hosted package tests require `workflow.get`, `workflow.set` and `workflow_policy.get`.
- Budget discovery uses `workflow_policy.get` and budget changes use `workflow_policy.set`. Fences require `workflow.revoke`.
- Execution, approval, cancellation and operational reads use `workflow.exec`, `workflow.approve`, `workflow.cancel` and `workflow.run.get` as specified per method. Inspection adds `workflow_policy.get` and `workflow.evidence.get`. Consented reads require `workflow.get`, `workflow_policy.get`, `workflow.exec` and `workflow.evidence.get`.
- Evidence access needs `workflow.evidence.get`. Replay also needs `workflow.evidence.replay` and `workflow.get`. Export also needs `workflow.evidence.export`. Deletion requires `workflow.evidence.del`.
- No blanket sync permissions changed. Explicit candidate and library sync uses `workflow.get`, `workflow.get.mtd`, `workflow.set` and `workflow.set.mtd`. Policy, connection and table sync uses `workflow_policy.get`, `workflow_policy.get.mtd`, `workflow_policy.set` and `workflow_policy.set.mtd`. Granting Secret references requires `secret.get` and access to each referenced Secret. Pruning uses `workflow.del` or `workflow_policy.del` respectively.

### Changed (breaking): `AISessions.StartSession` starts saved agents through the API

- **The SDK no longer reads the agent or its secrets.** `StartSession` used to read the `ai_agent` record and its `hive://secret/` references with the caller's key, then send the credentials to the AI Sessions service itself. It now asks the LimaCharlie API to start the agent (`POST /v1/orgs/{oid}/ui_actions/execute` with `source_hive` `ai_agent` and `trigger_source` `api`). The org's own datacenter reads the agent and its credentials and creates the session, as a D&R rule does, so every credential family the agent can use (an Anthropic key, another provider with its credentials, Bedrock, Vertex) now starts. Keys never reach the caller.
- **Options.** `Prompt` is now **appended** to the agent's prompt instead of replacing it. `Data` is sent as an object and rendered by the server like a detection's data (it is no longer turned into YAML inside the prompt). Model, effort, token budget, permission mode, tool lists, plugins and the system prompt suffix, and any limit looser than the agent's own (budget, TTL, turns, turning `one_shot` off), need permission to edit the agent (`ai_agent.set`); without it the start is refused with code `override_not_permitted`. `IdempotentKey` is generated per call when not given, so the SDK's own resend after a 429 never starts a second session.
- **Removed options.** `Environment`, `AnthropicKey`, `LCAPIKey` and `LCUID` stay in `StartSessionOptions` so callers compile, but are deprecated: setting one makes `StartSession` return an error wrapping `ErrStartSessionOptionRemoved`, and nothing is sent.
- **Answer.** The returned `Dict` holds `session_id`, `was_existing`, `was_debounced` (a start queued behind a running session by the agent's debounce key has an empty `session_id`) and `idempotent_key`. Once the start was sent, every failure is an `*AISessionStartError` with the HTTP status (0 when no answer could be read), the API's `Code` (the `AISessionStart*` constants), its message, for `rejected` the AI Sessions code, and the `IdempotentKey` the start was sent with. `OutcomeUnknown()` is true when the session may have started: the API answered `"outcome_unknown": true`, no answer could be read, or something in front of the API failed with a 5xx and no code. Then call `StartSession` again with the same `IdempotentKey` to get that session (`was_existing`) instead of a second one. `Retryable()` is true for those and for the refusals that may pass later (`capacity`, `rate_limited`, `conflict`, `unavailable`, `agent_lookup_failed`).

### New permissions: `AISessions.StartSession`

- `StartSession` needs `ai_agent.exec` on the org, and `ai_agent.set` as well for the overrides listed above. It no longer needs `ai_agent.get` or read access to the agent's secrets.

### Removed (breaking)

- **The Investigation Engine hives are gone from sync.** The experimental `investigation_policy`, `investigation_pack` and `investigation_plan` hives are no longer part of `KnownHives` or `SyncAll()`, and sync no longer treats them specially (apply order, compare-and-swap writes, deferred removals, template and pack dependencies). This supersedes the entries below that describe them. Naming one in `SyncOptions.SyncHives` still fetches and pushes it like any other hive, where the API serves it. No new permission, and a full sync no longer needs the `investigation_plan.*` or `investigation_policy.*` permissions. The older `investigation` hive is unaffected (sync never carried it).
- **Legacy services ("replicants") are gone from the SDK.** They were retired in favor of extensions. Removed: `Organization.ServiceRequest` (use `ExtensionRequest`), the integrity, exfil, yara and logging-rule helpers (`IntegrityRules`, `IntegrityRuleAdd`/`Delete`, `ExfilRules`, `ExfilRuleEventAdd`/`Delete`, `ExfilRuleWatchAdd`/`Delete`, `YaraListRules`, `YaraRuleAdd`/`Delete`, `YaraListSources`, `YaraGetSource`, `YaraSourceAdd`/`Delete`, `ArtifactsRules`, `ArtifactRuleAdd`/`Delete`) with their types, and the matching `MockServer` service handlers and fields. Artifact upload and export are unchanged.
- **Sync fails loudly on a legacy service instead of ignoring it.** `SyncPush` (dry runs included) returns a `*LegacyServicesRetiredError` when the config has a `replicant` or `service` entry under `resources` (even an empty one), or a non-empty `integrity`, `exfil`, `artifact` or `yara` section. The error names the extension to use (`ext-integrity`, `ext-exfil`, `ext-artifact`, `ext-yara`; subscribe through `extensions`). `SyncFetch` returns the same error when `SyncIntegrity`, `SyncExfil`, `SyncArtifacts` or `SyncYara` is set. Those four fields remain, deprecated, so callers keep compiling; `SyncAll()` no longer sets them. `SyncFetch` leaves the `replicant` and `service` resource categories out, so a fetched config can still be pushed back. The `yara` hive is unaffected. No new permission.

### Changed

- **Workflow source checks refuse grants and history in the source.** `ValidateWorkflowSource` (and so `WorkflowPutSource` and `CheckWorkflowSyncConfig`) refuses a source whose top level holds a policy field (`sha256`, `allow_manual`, `dr_rules`, `identity`, `http_hosts`, `extensions`, `connections`, `webhook_secret`, `allow_schedule`, `allow_subflow`) or `revisions`, and a `triggers` that is not an object. `WorkflowPutPolicy` now also refuses an `Identity` that is not `hive://secret/<name>`. No new permission.
- **The organization and group add calls are no longer replayed after an ambiguous failure.** `Organization.AddUser`, `Group.AddMember`, `Group.AddOwner` and their `WithResult` forms now retry only a 401 (after a JWT refresh) or a 429, like `InviteUser`. A transport error, a 5xx or an answer that cannot be parsed is returned as is. Before, the client replayed the add after a lost answer, and the replay could send the legacy invite email twice or answer "already a member" (no role echoed) for a grant the first attempt had made. After such an error the person may or may not have been added: check the user list or the group before concluding either way. No new permission.
- **LCQL queries run through the Search API.** `Organization.Query`, `QueryAll` and their `WithContext` forms now submit to the Search API (`POST /v1/search` on the search host) instead of the replay service, so LCQL is served and billed like any other search. The query keeps its time range as its first segment (`-1h | ...`, `-2h to -1h | ...`, `2025-01-01 to 2025-01-15 | ...`); the SDK reads it with the LCQL grammar's rules (a Go duration relative to now, else a date, UTC when it names no zone) and sends it as the search window. A query whose range cannot be read fails before anything is sent. What changes for callers:
  - Rows still carry the event under `data`, and now also its identity under `mtd`.
  - `QueryResponse.Stats` holds the Search API's statistics (`eventsScanned`, `billedEvents`, ...) rather than replay's (`n_billed`, ...).
  - The new `QueryResponse.Partial` is set when the results are known to be non-exhaustive; a whole-search `Query` merges it across pages.
  - A cursor is an opaque token naming a search and a page in it. Cursors issued by the replay service cannot be resumed and are refused with an error that says so.
  - `QueryRequest.LimitEvent` and `LimitEval` are deprecated and ignored: the Search API has no processed-event limit. Bound results with `LIMIT` in the query.
  - Stream `"detect"` is sent as the Search API's `"detection"`.
  - The new `QueryIterator.Close` cancels an unfinished search server-side, best effort.
- **LCQL validation and billing estimates use the Search API.** `ValidateLCQLQuery`, `EstimateLCQLQueryBilling` and `ValidateAndEstimateLCQLQuery` call `POST /v1/search/validate`, which answers both in one request, so the estimate is at the Search API's rates. A query the server rejects, or whose time range cannot be read or is outside what the Search API accepts, is a `ValidationResponse.Error`; `EstimateLCQLQueryBilling` returns it as an error. A request the Search API refuses outright (an HTTP 4xx, such as a missing permission) is returned as an error rather than as `ValidationResponse.Error`. `SearchStats` gains `BilledEvents` and `FreeEvents`. D&R rule and USP mapping validation are unchanged.
- **The User-Agent names the SDK version, Go version and platform.** Every request now sends `limacharlie-sdk-go/<module version> (<go version>; <os>/<arch>)`, with the version read from the binary's build information, instead of a bare `limacharlie-sdk`. The new `ClientOptions.UserAgent` puts the calling program's own product token in front (`my-tool/1.4.0 limacharlie-sdk-go/...`); it must be a valid header value of at most 256 bytes, and `NewClient` refuses anything else. It is kept from the inline options even when a loader supplies the credentials. This covers the REST API, the JWT exchange, replay and validation requests, artifact upload and export downloads, payload transfers and the Spout websocket. Webhook sends carry `lc-sdk-webhook` followed by the same User-Agent, the caller's token included.

### Fixed

- **`GetHistoricEvents` no longer ends the program on an unreadable page.** A page without compressed events made the pager close a decompressor it never had, and the panic, in the pager's own goroutine, could not be recovered by the caller. It is now an `IteratedEvent` with an `Error`. No new permission.

### Added

- **Historic records one page at a time, in bounded memory.** `HistoricalDetectionsLimited`, `HistoricEventsLimited` and `AuditLogsLimited` read one page as a stream and keep its first records within `PageLimits`, as `json.RawMessage`, whatever the page's size. `HistoricalDetections`, `GetHistoricEvents` and `GetAuditLogs` hold whole pages, which are bounded by records and not by bytes. The `LimitedRecords` returned says when records were left out (`Omitted`, with no cursor to go on from) and otherwise carries the `NextCursor`. `GetAuditLogsOptions.Cursor` starts either audit log call from a page. A page that arrived whole and cannot be read is requested once, not four times, also when it is its compressed records that are cut short. No new permission.
- **`ClientOptions.MaxResponseBytes` and `ClientOptions.BeforeDecode`.** The first refuses a response larger than it with a `ResponseTooLargeError`, without asking for it again. The second is called with the size of each response before it is decoded, so a program making many calls at once can decode the large ones in turn. Both are off by default, and are kept when a loader supplies the credentials. They cover the REST API, replay and validation requests, and the content of compressed sensor lists; calls that read a response as a stream are outside them.
- **`Organization.PayloadReader`** downloads a payload as a stream. No new permission.

- **`QueryIterator.NextLimited` reads a page of an LCQL query in bounded memory.** `Next` holds the whole page, which the Search API bounds by rows and not by bytes: a page can be hundreds of megabytes, and takes 6 to 18 times that once decoded. `NextLimited(PageLimits{MaxRows, MaxBytes})` reads the page as a stream and keeps only its first rows within the limits, as `json.RawMessage`, and never facets or timelines. The `LimitedPage` it returns says when rows were left out (`RowsOmitted`) and when so much followed them that the end of the page was not read (`RestUnread`: `Partial` is then unknown and the iterator cannot go on). At most 64 MiB is read past the last row kept, whatever follows it. A page that arrived whole and cannot be read is requested once, not four times. `Next`, `Query`, `ExecuteSearch` and the other search calls are unchanged. No new permission.

- **Workflows across organizations (experimental).** New hives `workflow_fleet` (in the controller: `WorkflowOrgFleet`, `WorkflowGetOrgFleet`, `WorkflowPutOrgFleet`, `WorkflowOrgFleetFromGroup`) and `workflow_delegation` (in each target, one per role: `WorkflowDelegation`, `WorkflowGetDelegation`, `WorkflowPutDelegation`), checked strictly (no unknown or misspelled field, no null, no duplicate key, unique lists, no wildcard). `WorkflowPolicy` gains `Fleets`; a source holding `fleets` or a delegation field is refused. `CheckWorkflowMultiOrgSource` and `WorkflowTargetedSteps` check the `organization` step field and the `remote_workflow` and `for_each_org` steps locally; `WorkflowSourceGrants` lists what a workflow run elsewhere needs. `WorkflowRun` gains `OrganizationScope`, `OrganizationRuns` and `DelegatedFrom`, and `ParseWorkflowForEachOrgOutput` reads a `for_each_org` result. `WorkflowPlanOrgDispatch` is a read-only dry run of a targeted step: exact targets, role, digest, limits, units against the current budget and each readable target's grant, with what could not be read reported as unknown. `WorkflowPreflight` checks a policy's fleets (`fleet_missing`, `fleet_disabled`, `fleet_expired`, `fleet_invalid`), and `CheckWorkflowSyncConfigFor` adds offline checks that need the organization's id. Catalogs announce the feature as `WorkflowCapabilityMultiOrg`. Without these fields every workflow behaves as before.
- **Opt-in sync of fleets and delegations.** `WithWorkflowOrgSync(opts, fleets, delegations)`. Neither hive joins `KnownHives` or `SyncAll()`, so a full sync never reads them. A push writes fleets before policies and delegations last, as compare-and-swap writes, and removes stale ones only after every hive is written.

  **Permissions:** no new permission name. Reading either hive needs `workflow_policy.get` and `workflow_policy.get.mtd`; writing needs `workflow_policy.set` and `workflow_policy.set.mtd` (and `workflow_policy.get`); removing needs `workflow_policy.del`. Writing or re-enabling a delegation with an identity also needs `secret.get` on that secret. Remote grants require read access to each enabled local policy and the secrets it uses, including shared connection secrets. `WorkflowPlanOrgDispatch` reads with `workflow.get`, `workflow_policy.get` and `workflow.run.get` in the controller, and `workflow_policy.get` in the targets it inspects.

- **`RelocateLCQLErrorToCallerQuery(msg, query, sent string) string`.** For a caller that puts text in front of a query before handing it over (a default time range such as `-720h | `), it moves the positions in the LCQL parse error reported for `sent` back into `query`, counted the way the parser counts them. Any other message, and any position outside the caller's text, comes back as it is. No new permission.

- **Workflow run usage and limits (experimental).** `WorkflowGetUsage` reports the runs counted in the current or one of the 12 previous UTC months, for the organization and, in pages of 100, per workflow, with each current monthly limit. `WorkflowSetRunBudget` sets the organization's or a workflow's limit as a compare-and-swap that is never replayed after an ambiguous failure. A start over either limit, webhook starts included, fails with the new error code `WorkflowErrRunBudgetExceeded` (HTTP 409). Catalogs announce the feature as `WorkflowCapabilityRunBudgets`.

  **Permissions:** reading usage needs `workflow.run.get`; setting a limit needs `workflow.run.get`, `workflow_policy.get` and `workflow_policy.set`.

- **Experimental Workflows API.** Added typed methods for authoring, running and inspecting workflows. The SDK checks source digests and requires an explicit idempotency key. Use `IsWorkflowOutcomeUnknown` to handle an ambiguous run mutation. The SDK does not automatically repeat it.
- **Opt-in sync.** Select workflow definitions and policies independently with `WithWorkflowSync`. Neither hive joins `KnownHives` or `SyncAll()`, so existing full backups need no new permissions. Use `CheckWorkflowSyncConfig` to compare source and policy digests offline, or `WorkflowPreflight` and `WorkflowFleetPreflight` to check deployed records.
- **Workflows studio operations (experimental).** `WorkflowRecoverRun`, `WorkflowSignalRun`, `WorkflowImpact` (batch simulation over 1 to 32 sample inputs, counts only), `WorkflowOperations` (run counts by workflow and state over 1h/24h/7d/30d), `WorkflowListReviews`, `WorkflowAddReview`, `WorkflowDecideReview` (never writes a policy) and `WorkflowCheckConnection`. The two reads are re-sent like any read; every other call, including the costly impact and connection check, is sent once and reported with `IsWorkflowOutcomeUnknown` after an ambiguous failure. `WorkflowRun` gains `SignalID`, `ApprovalsRequired` and `ApprovalsReceived`; `WorkflowCatalogConnector` gains `Provider`, `Required`, `Kinds`, `Example` and `Setup`; new `WorkflowCapability*` constants name the studio features. Answers never carry inputs, mocks, arguments, outputs or credentials.
- **Staged workflow promotion across orgs (experimental).** `WorkflowFleet` (`ParseWorkflowRollout`, `NewWorkflowFleet`, `Plan`, `Promote`, `CheckHealth`, `Rollback`) promotes one workflow over the explicit orgs of a declarative rollout, stage by stage: digest-based drift per org, a mandatory dry-run/execute mode, a preflight that blocks a whole stage before any write, compare-and-swap source-then-policy writes at bounded concurrency, a health gate from `WorkflowOperations` between stages, and an explicit policy-only rollback. It only changes a policy's `sha256` between the two digests the rollout names: it never creates a source or policy record and never adds or removes a grant.

**New permissions for Workflows**

- `WorkflowCatalog`, `WorkflowValidate`, `WorkflowSimulate` and `WorkflowImportStory` require `workflow.set`.
- `WorkflowStartRun` requires `workflow.exec`. `WorkflowListRuns` and `WorkflowGetRun` require `workflow.run.get`. `WorkflowDecide` requires both `workflow.approve` and `workflow.run.get`. `WorkflowCancelRun` requires `workflow.cancel`.
- Reading and syncing the `workflow` hive uses `workflow.get` and `workflow.get.mtd`. Writes require `workflow.set` and `workflow.set.mtd` in addition to read access. Removal requires `workflow.del`.
- The `workflow_policy` hive has separate `workflow_policy.get`, `workflow_policy.get.mtd`, `workflow_policy.set`, `workflow_policy.set.mtd` and `workflow_policy.del` grants. Binding an identity or expanding its authority requires read access to the referenced secret.
- A strict fetch with an explicitly selected hive fails if the key lacks read access unless `SkipUnauthorizedHives` is enabled.

- **Workflow revisions, rollback and replay (experimental).** A `workflow` record can keep up to 10 earlier sources, byte for byte, under `revisions` (`WorkflowMaxRevisions`; the source and its revisions together at most 512 KiB, `WorkflowMaxRecordSourceBytes`). The runtime runs exactly the source or revision whose digest the policy approves, so an edited source is a draft while the approved one keeps running. Nothing here writes a policy or approves anything.
  - `WorkflowPutSource` now keeps the source it replaces as the newest revision (newest first, each text once). When the history is full it drops the oldest revision, never the one the policy approves; it reads the policy only then, and writes nothing if the policy cannot be read. A new record starts without history.
  - `WorkflowPutSourceRecord` writes a source and its whole history exactly as given (`WorkflowSourceWrite`; nil `Revisions` leaves the field out, which keeps the old behaviour: an unapproved source stops new runs). `ValidateWorkflowRevisions` checks a history offline.
  - `WorkflowRollbackSource` restores a revision, by digest, as the source and keeps the replaced source in the history. The restored source is a draft until its digest is approved, unless it already is.
  - `WorkflowSourceRecord.Revisions` and `SourceFor(sha256)` read the history.
  - `WorkflowReplayRun` (`POST /runs/{run_id}/replay`) shows the recorded path on the original plan. An optional source must match the executed digest. Use simulation with sample inputs for mock responses. It has no effect and is retried like a read.
- **Workflow policy grants for connections and triggers (experimental).** `WorkflowPolicy` gains `Connections` (at most 16 named `WorkflowConnection` credentials: a public `Host` that `HTTPHosts` lists, a `hive://secret/<name>` `Secret`, a `Kind` of `bearer`, `basic`, `api_key` (with `Header`) or `oauth2` (with an https `TokenURL` on a listed host)), `WebhookSecret`, `AllowSchedule` and `AllowSubflow`. `WorkflowPutPolicy` checks them locally before writing.
- **Workflow webhooks (experimental).** `WorkflowSendWebhook` signs and sends one delivery to `/v1/workflows/{oid}/hooks/{workflow}` without a JWT; `WorkflowWebhookSignature` computes the `X-Workflow-Signature` for callers that send their own requests. A delivery is sent once and its errors never quote the body.
- **More from the Workflows runtime (experimental).** `WorkflowListRunsOptions` gains `Workflow` and `Step` filters. `WorkflowRun.Trace` lists the steps a run went through as metadata (`WorkflowTraceStep`: no values). `WorkflowCatalog` gains `Connectors` and `Capabilities`; check a feature with `HasCapability` before using it, since an older service announces none.
- **Preflight and sync checks follow revisions and triggers.** `WorkflowPreflight` counts a policy that approves a kept revision as ready (`ApprovedRevision`, issue `draft_pending`), reports `Schedule`, `Webhook` and `AllowSubflow`, and flags `webhook_secret_missing` and `schedule_not_allowed`; `no_trigger` now accounts for schedules, webhooks and subflows. `CheckWorkflowSyncConfig` accepts `revisions` (`revisions_invalid` when they break the bounds), reports `approved_revision` instead of `digest_mismatch` when the policy approves a revision the configuration carries, checks policy grants (`policy_invalid`), and flags the same trigger issues. Sync still writes records exactly as the repository holds them: dropping `revisions` there drops them in the org.

**New permissions for workflow revisions and replay**

- `WorkflowReplayRun` requires both `workflow.run.get` and `workflow.set`.
- `WorkflowPutSource` and `WorkflowRollbackSource` also need `workflow_policy.get` when the history is full and the oldest revision must go; without it they write nothing.
- Writing a policy with `Connections` or `WebhookSecret` (or widening what they grant) requires read access to each secret they name, as for `Identity`.
- `WorkflowSendWebhook` uses no API key or JWT: the webhook secret's value is the credential.

- **Create a person's account in one step with `Client.InviteUser` (`Organization.InviteUser`).** It calls `POST /invite/user`, which creates the LimaCharlie account for an email that has none and emails a set-password link, so the person can then be added to an organization or group. The typed `InviteUserResponse` says which of three things happened: neither flag set (account created, link emailed; `AccountCreated()` is true), `Exists` (the account was already there, nothing sent), or `SSORequired` (the email domain enforces single sign-on, so nothing was created or sent; the person signs in once with company SSO, then can be added). Call it before `AddUser`, `Group.AddMember` or `Group.AddOwner` with `inviteMissing` set; those calls alone only email a legacy "sign up, then ask again" notice when the account is missing, and can still answer with that notice if the new account cannot be resolved yet, so check their answer. It is a user-level call: with an organization API key it gets a 401 (`RESTError.StatusCode()`) and creates nothing, and the group adds need a person's credentials anyway. Only a JWT-expiry 401 (after a refresh) or a 429 is retried; a transport error, a 5xx or an answer that cannot be parsed is returned and not replayed, because a replay after a lost answer would report `Exists` for an account this call created. An answer that is not a JSON object is an error. `Group.AddMemberWithResult` and `Group.AddOwnerWithResult` return the API's answer (`GroupAddResponse.InviteSent()`), so a sent legacy invite can be told from an add (the answer does not tell a new grant from an existing role); `AddMember` and `AddOwner` keep their signatures and still ignore the body (they also stop retrying after an ambiguous failure, see Changed). When the JWT refresh after a 401 fails, the original API error is now wrapped (`errors.As` finds the `RESTError`). `MockServer` serves `/v1/invite/user`. No new permission.

- **`StartSession` carries the `ai_agent` record's `system_prompt_suffix`.** It is copied into the inline profile like the other profile fields, and `StartSessionOptions.SystemPromptSuffix` replaces it (an empty string clears it; nothing is sent then). AI Sessions appends it, unchanged, to the end of the system prompt, so fixed instructions kept there are identical in every session and the AI provider's prompt cache can reuse them. Per-run details still belong in `Prompt` or `Data`. No new permission.

- **Read organization retention with `Organization.GetRetention`.** Requires `org.conf.get`. Pass `GetRetentionOptions{IncludeEstimate: true}` to request the live footprint and monthly upload estimates for the whole bucket, including artifacts. Months without estimates are omitted. A nil `UsageEstimate` indicates the API did not return an estimate.

- **A push can go on past a refused hive record.** With the new `SyncOptions.ContinuePastRefusedRecords` set, `SyncPush` no longer stops at the first hive record the API refuses (a verdict on that record: a 400 carrying one of the API's verdict codes, `INVALID` (for example an investigation template in the old format, `[legacy_template_format]`), `INVALID_RECORD` or `INVALID_EXPIRY_TIME`, or the hive's validation envelope, and not marked as worth retrying). It applies every other record and reports the ones it did not apply. The new `SyncPushWithReport` and `SyncPushFromFilesWithReport` return a `SyncPushReport` with two lists: `Refused` (hive, key, operation `add`/`update`/`remove`, the most specific code the API gave such as `legacy_template_format`, `policy_enum` or `INVALID`, and its message) and `Skipped`, the records not written because they depend on a refused or skipped one (`DependsOn`). A record is skipped when it uses a record refused or skipped earlier in the push: an `investigation_plan` record that calls a check (`use: template:<name>`, `check: template:<name>`) or uses a pack (`use: <pack>`), and any hive record whose data names `hive://<hive>/<key>`. In a forced push with the option, every hive's removals wait until all hives are written and run in the reverse of the hive order (as the investigation hives already did), except that a stale record is removed before the stale records it uses; a record that stays (refused or skipped, in a write or its own removal) keeps every record it still uses, directly or through other stale records. The exception is stale records that use each other (a cycle): they are removed in hive order, so a refused removal of one does not bring back the ones removed before it. `SyncPushReport.Summary()` (and so the error text) names the first 20 records (each message cut at 256 characters, at most 5 dependencies each) and counts the rest. The `secret`, `yara` and `lookup` records stay strict: the sections applied before the hives (extensions, D&R rules, outputs) use them and sync cannot tell which, so a refused write of one still stops the push (a refused removal of one is reported and the push goes on). `SyncPush` with the option returns a `*SyncRecordsNotAppliedError` (`errors.Is(err, ErrSyncRecordsNotApplied)`) naming the records when any were not applied, joined with the push's own error when it also stopped on one, so a partial push is never reported as a success. Every other failure still stops the push: 5xx, rate limits (`RATE_LIMIT_EXCEEDED` included), missing permissions (`UNAUTHORIZED`, `PERMISSION_ERROR`), a concurrent writer (`ETAG_MISMATCH`), `UNKNOWN_HIVE`, any other error code, an answer without the API's error code, a hive that cannot be read, and any section other than `hives`. In a forced push, a record already gone when it is removed (`RECORD_NOT_FOUND`) counts as removed. A dependency on a record of a hive applied later, or between checks that call each other, is not caught; the hive judges those. Without the option nothing changes: the push stops at the first refused write, as before, and the new report is always empty. No new permission.

- **Workflow governance, shared records and inspection (experimental).** All optional; check the matching catalog capability (new `WorkflowCapability*` constants: `contextual_launch`, `inspection`, `preview_read`, `records`, `governance`, `monitoring`, `shared_connections`, `team_library`).
  - A source may declare a root `launch` (1 to 6 entries, one per kind: `detection`, `sensor`, `sensors`, `case`, `event`, `artifact`) binding declared inputs to item fields of the same type (`WorkflowLaunchFields`, `WorkflowSourceLaunches`). `ValidateWorkflowSource` checks it, and now also refuses every new policy field in a source. Preflight and `CheckWorkflowSyncConfig` flag `launch_not_allowed` when the policy does not allow manual starts.
  - `WorkflowPolicy` gains `InspectSeconds`/`InspectFields` (`ValidWorkflowFieldPath`), `SharedConnections`, `RequireReview`, `RequireTests`, `Owner`, `MaxActive`, `MaxStartsPerHour`, `Paused`, `Monitor` (`WorkflowMonitor`), `Tables`, `AIAgents`/`AIMaxBudgetUSD`/`AIMaxSteps` and `PrivateActions`, all checked locally by `WorkflowPutPolicy`.
  - New hives `workflow_connection`, `workflow_table` and `workflow_library` with `WorkflowGet`/`WorkflowPut` `SharedConnection`, `Table` and `LibraryItem` (strict decoding; library content is checked for repeated keys, secret references and credential-named strings, and a tests record for its schema: `WorkflowTests`), `ValidateWorkflowTableRow`, and opt-in sync through `WithWorkflowSharedSync`. `OptInSyncHives` now applies them in dependency order (connections, tables, sources, library, policies), and sync writes them as compare-and-swap like the other workflow hives.
  - New calls `WorkflowInspectRun`, `WorkflowPreviewRead`, `WorkflowSearchRecords`, `WorkflowChangeRecord`, `WorkflowReconcileRun` and `WorkflowListMonitors`. Field maps (`WorkflowFields`) accept only field paths with scalar values, and they, `WorkflowRecordValue` and the new `WorkflowInputValues` redact their values when formatted. The values a caller sends are typed the same way (`WorkflowChangeRecordRequest.Value` is a `WorkflowRecordValue`, `WorkflowPreviewRequest.Inputs` a `WorkflowInputValues`; plain `map[string]any` values still assign to both), so formatting a request never prints them. `ValidateWorkflowTableRow` accepts every Go integer and float kind for a number column and refuses a `json.Number` that is not a JSON number literal, NaN and infinities. `WorkflowRun` gains optional `Prompt` and `Usage`.
  - `WorkflowPreflight` reports `Launch`, `Paused`, `RequireReview` and `RequireTests`, and reads the shared connections, tables and tests record the policy relies on (`connection_missing`, `connection_disabled`, `connection_invalid`, `connection_host_not_allowed`, `table_missing`, `table_disabled`, `tests_missing`, `tests_disabled`, `tests_invalid`, `paused`, `unsupported_feature`); any of them leaves `RecordsReady` false. `CheckWorkflowSyncConfig` checks the same references offline (`connection_not_in_config`, `table_not_in_config`, `tests_missing`, `connection_invalid`, `table_invalid`, `library_invalid`, `record_invalid`).

**New permissions for workflow governance, shared records and inspection**

- No new permission name. Reading the `workflow_connection` and `workflow_table` hives uses `workflow_policy.get` and `workflow_policy.get.mtd`; writing uses `workflow_policy.set` and `workflow_policy.set.mtd` (and `workflow_policy.get`); removal uses `workflow_policy.del`. Writing a `workflow_connection` record, or a policy whose `shared_connections` grant one, also needs read access to every secret the record names (`secret` and `test_secret`).
- The `workflow_library` hive uses `workflow.get`, `workflow.get.mtd`, `workflow.set`, `workflow.set.mtd` and `workflow.del`.
- None of the three joins `KnownHives` or `SyncAll()`. A fetch that selects one with a key lacking its read permission fails unless `SkipUnauthorizedHives` is set.
- `WorkflowPreflight` now also reads those hives when the policy uses them; without the read permission the record is reported `unauthorized`.
- `WorkflowInspectRun` requires `workflow.run.get`, `workflow.get`, `workflow_policy.get` and `workflow_policy.set`. `WorkflowPreviewRead` requires `workflow.get`, `workflow.set`, `workflow_policy.get`, `workflow_policy.set`, `workflow.exec` and `secret.get`, and counts against the quota. `WorkflowSearchRecords` requires `workflow.run.get`, `workflow_policy.get` and `workflow_policy.set`; `WorkflowChangeRecord` also `workflow.exec`, and counts against the quota. `WorkflowReconcileRun` requires `workflow.run.get`, `workflow.exec` and `workflow.approve`, and counts against the quota. `WorkflowListMonitors` requires `workflow.run.get`.

**New permissions for Workflows studio operations and fleet promotion**

- `WorkflowRecoverRun` requires `workflow.run.get`, `workflow.exec` and `workflow.approve`. `WorkflowSignalRun` requires `workflow.run.get` and `workflow.exec`. Both count against the org's run quota.
- `WorkflowImpact` requires `workflow.set` and counts against the run quota.
- `WorkflowOperations` requires `workflow.run.get`.
- `WorkflowListReviews` requires `workflow.get`; `WorkflowAddReview` requires `workflow.get` and `workflow.set`; `WorkflowDecideReview` requires `workflow.get` and `workflow_policy.set`.
- `WorkflowCheckConnection` requires `workflow_policy.get`, `workflow_policy.set` and `secret.get`, and counts against the run quota.
- `WorkflowFleet.Promote` requires, in each org, `workflow.get`, `workflow.get.mtd`, `workflow.set`, `workflow.set.mtd`, `workflow_policy.get`, `workflow_policy.get.mtd`, `workflow_policy.set` and `workflow_policy.set.mtd`, plus `secret.get` when the policy binds a secret, and `workflow.run.get` for a stage with a health gate (`CheckHealth` needs `workflow_policy.get` and `workflow.run.get`). `Rollback` needs the same without `workflow.set` and `workflow.set.mtd`. Missing permissions are reported per org as `unauthorized` before anything is written.

### Fixed

- **A 2xx answer other than 200 is a success.** The REST client read every status but 200 as an error, then replayed the request. The ai-sessions manager answers a new session with `201 Created`, so `AISessions.StartSession` reported a failure for a session it had started and sent the create three more times: one call started four sessions. Any 2xx now succeeds, and its body is decoded as before. No new permission.
- **`AISessions.StartSession` sends the create once.** Like the organization add calls, it retries only a 401 (after a JWT refresh) or a 429; a transport error, a 5xx or an unreadable answer is returned as is, because the manager may already have started the session. After such an error, list the org's sessions before starting another. No new permission.
- **`AISessions.StartSession` says plainly when it cannot start an agent.** It forwards only an Anthropic API key (`anthropic_secret`, or the `AnthropicKey` override). An `ai_agent` record without `anthropic_secret` that uses a non-Anthropic `provider`, a `credentials` map, or a `bedrock` or `vertex` block was sent with an empty key and refused by the server with "one of anthropic_key, federation, bedrock, or vertex is required". It now fails before anything is sent, with an error naming what the record uses, saying it cannot be started this way, and pointing to a D&R rule or the LimaCharlie CLI. No secret is read for such a record. Records with `anthropic_secret` are sent as before. No new permission.
- **Reading a workflow policy and writing it back no longer drops fields.** `WorkflowGetPolicy` keeps the fields this SDK does not know, and `WorkflowPutPolicy` writes them back unchanged, so an older SDK cannot remove a grant or a limit a newer service added. A fleet promotion already copied the stored policy; a policy with `shared_connections` now also needs `secret.get` there, as one that binds an identity does. No new permission.

- **A forced sync no longer removes what a workflow policy still uses before the policy is written.** With `IsForce`, stale `workflow`, `workflow_connection`, `workflow_table` and `workflow_library` records (and, when the push writes `workflow_policy` or `workflow_connection` records, stale `secret` and `ai_agent` records) are removed only after every write succeeded, in the reverse of the apply order, so a failed policy write leaves the old records the stored policy grants in place. With `ContinuePastRefusedRecords`, a policy's source, shared connections, tables, tests record (with `require_tests`) and AI agents count as records it uses: a refused or skipped policy keeps them, and a policy update waits for the ones it starts using. No new permissions.

- Workflow fleet health checks reject counts for the wrong window and report failed reads per organization. Cancellation stops promotion before the next record update, including between source and policy. No new permissions.

- **The SDK sends the standard `Bearer` authorization scheme.** Requests now carry `Authorization: Bearer <JWT>` instead of `bearer <JWT>`, so AI Sessions calls made with a JWT and no API key (`Organization.AI()` org-scoped calls, and the user-scoped session calls in every mode) are accepted instead of failing with 401. No new permission.

- Workflow and workflow policy creates now check for competing writes in Hive, including during sync. Unexpected success statuses without a valid run receipt and HTTP 408 are treated as uncertain outcomes.

- **LCQL query errors point into the query you passed, too.** `Query`, `QueryAll` and their `WithContext` forms send the Search API only what follows the query's time range, so a parse error it returned (`failed to transcode query: 1:38 (37): ...`), at submit or from a page, counted its positions from there. They are now worked out again in the query as passed, the way `ValidateLCQLQuery` already does; nothing else in the error's text changes, and the server's JSON body keeps its encoding. The error wraps the one the call returned, so `errors.As` still finds the `RESTError` and its `StatusCode()`; that `RESTError`'s own `Error()` is still the server's text. A page fetched from a `Cursor` alone has no query to count in and keeps the server's positions. No new permission.

- **LCQL validation errors point into the query you passed.** `ValidateLCQLQuery`, `ValidateAndEstimateLCQLQuery` and `EstimateLCQLQueryBilling` send the Search API only what follows the query's time range, so the line, column and byte offset of a parse error (`failed to transcode query: 1:38 (37): ...`) counted from there: for `-24h | ...` every position was 7 characters short. Each position, in every error line, is now worked out again in the query as passed, counting a leading byte order mark, whitespace, newlines and multi-byte characters as the parser does; an error at the end of the input points at the end of the query, trailing whitespace included. Other validation errors are unchanged. The positions are exact once the Search API reports them against the query it was sent; a Search API that still counts from its own rewritten query reports them further along, and that shift is not undone here. No new permission.

- **`ExportArtifact` reports why an export failed and honours its deadline.** On an unexpected HTTP status the error now carries the start of the server's response (up to 1 KiB) instead of an empty message, because the body is read before it is closed. When the deadline passes while the export is still not ready (404), it returns an error saying so instead of an already-closed body, or a nil-pointer panic when the deadline had passed before the first attempt. The wait between attempts stops at the deadline rather than running up to 5 seconds past it.

- **Artifact upload and webhook errors are clean, and upload responses are closed.** A failed artifact chunk upload or webhook send no longer pads its error message with NUL bytes, and each artifact chunk upload now closes its response body.

- **A push writes a hive's records in a fixed order.** `SyncPush` used to write the records of one hive in Go map order, so which records were applied before a refused write changed from run to run, and a push that changed a check together with the templates that call it was refused or not by chance. Records are now written by name for every hive. For the `investigation_plan` hive the records of `kind: check` come first (a check that calls another check, with `use: template:<name>`, is written after the check it calls when the push holds both; checks that call each other fall back to name order), then every other record. A forced push removes records in the same fixed order: for `investigation_plan`, the reverse of the write order, so a template is removed before the check it calls. A dry run lists operations in the order a real push applies them. A push that succeeded before still succeeds. No new permission.

- **A fetch always skips a hive the API does not know.** `SyncFetch` and `SyncFetchWithReport` used to fail the whole org when a requested hive was one the API does not serve: some deployments have hives disabled (the investigation hives, for instance), so "sync everything" with an SDK or CLI that lists them failed there with `lc_error_code:UNKNOWN_HIVE`. A hive the API does not know holds nothing to back up, so it is now left out of `OrgConfig.Hives` and listed in `SyncFetchReport.SkippedHives` whether or not `SyncOptions.SkipUnauthorizedHives` is set. It is recognised from the structured `lc_error_code:UNKNOWN_HIVE` code in the response body, never from loose text. Every other error is unchanged, including `UNAUTHORIZED`, which stays fatal unless `SkipUnauthorizedHives` is set. `SyncPush` is unchanged too: a config with records for a hive the API does not know still fails, so a restore never silently drops data.

- **`SyncSkippedHive` has a `Reason`.** `SyncSkippedHive.Reason` (`json:"reason"`) is `"unauthorized"` (the credentials may not read the hive; `Permission` names the missing permission when the API gave one) or `"unknown_hive"` (the API does not know the hive; no `Permission`). The constants are `SyncSkipReasonUnauthorized` and `SyncSkipReasonUnknownHive`. This adds a field to the report, so callers that decode it keep working. No new permission is needed.

### Added

- **Sync carries the `investigation_pack` hive.** `KnownHives` and `SyncAll()` now include `investigation_pack`, the packs of shared checks the Investigation Engine's templates use, with the same treatment as `investigation_policy` and `investigation_plan`: records are passed through as written, and an existing record is written against the version listed at the start of the apply (compare-and-swap). A pack is applied after the settings record (`investigation_policy`) and before the templates (`investigation_plan`) that use it, so the engine never loads a template whose pack is not stored yet, and a pack write by an API key finds the settings record already in place. Removals of investigation records (forced pushes) now wait until every hive has been applied and run in the reverse order: templates, then packs, then the settings record. A refused write therefore removes nothing from these three hives. Every other hive removes as before.

  **New permissions: `investigation_pack` hive.** The pack hive uses the `investigation_plan` permission family: reading needs `investigation_plan.get.mtd` and `investigation_plan.get`; writing needs `investigation_plan.set` (+ `investigation_plan.set.mtd`), and removing a record needs `investigation_plan.del`. A key that already syncs `investigation_plan` needs no new permission, but Hive adds two rules for packs. An API key (as opposed to a person) can write a pack only when the enabled `investigation_policy/default` record carries the tag `allow-api-key-promotion` (setting that tag needs `investigation_policy.set.mtd`); without it every pack write fails and the push stops there. And a changed pack source must carry a higher `version` than the stored one, or the write is refused. Because the settings record is applied first, a push that removes the tag and also changes a pack fails on the pack: remove the tag in a separate push after the pack changes. A full `SyncFetch` with a key that lacks the read permission fails unless `SyncOptions.SkipUnauthorizedHives` is set. Like the other `investigation_*` hives it exists only in orgs where the Investigation Engine is enabled; elsewhere a fetch skips it (reason `unknown_hive`).

- **`SyncFetchWithReport` skips hives the credentials may not read.** With `SyncOptions.SkipUnauthorizedHives` set, a hive in `SyncHives` whose read fails with the API's `lc_error_code:UNAUTHORIZED` error is left out of `OrgConfig.Hives` (no key at all, not an empty map) instead of failing the whole fetch, and is listed in `SyncFetchReport.SkippedHives` (sorted by hive name) with the hive, the missing permission when the message names one, and the error. Any other error stays fatal, and with the option unset behaviour is unchanged. This is for callers that expand "all hives" and so cannot know which hives a key covers: each new hive added to `KnownHives` otherwise breaks every backup run with a key that predates its permission. `SyncFetch` keeps its signature and calls `SyncFetchWithReport`. The unauthorized error is recognised from the structured error code in the response body, never from loose text. `syncFetchHive` now waits for every fetch and reports the first failure by hive name, so which error is returned no longer depends on timing.

- **Sync carries the `sensor_auto_upgrade` org value.** `SyncFetch` and `SyncPush` with `SyncOrgValues` now read and write `sensor_auto_upgrade`, which keeps an org's sensors on a sensor release channel. The value names the channel, `"stable"` or `"latest"`; `"true"` means stable. Unset, empty and `"false"` all mean off. Sync passes the value through as written, and the API refuses a value it does not know: an API from before channels accepts only `"true"` and `"false"`. Setting it takes the `module.update` permission as well as `org.conf.set`. An API that does not know the value yet answers the read with an error, which sync already treats as "not set", so this is safe against any deployment.

- **Sync carries the `retention_months` org value.** `SyncFetch` and `SyncPush` with `SyncOrgValues` now read and write `retention_months`, the org's data retention in months (`"12"`, `"18"`, `"24"` or `"36"`; unset means `"12"`). Setting a value above `"12"` takes a paid plan and the `billing.ctrl` permission as well as `org.conf.set`: when the API refuses, `SyncPush` fails with an error that names `retention_months` and carries the API's message. A forced push never clears it, since the API only accepts the four values: a config that does not name it leaves the org's value alone, and `retention_months: "12"` is how a config goes back to the default.

- **A forced push never clears `sensor_auto_upgrade`.** `SyncPush` with `IsForce` removes the org values a config does not mention. `sensor_auto_upgrade` is exempt: a config that does not name it leaves the org's value alone, so a template written before the value existed cannot turn off what an org's owner turned on. To turn it off, name it: `sensor_auto_upgrade: "false"`.

- **Sync carries Cloud Security, Email Security and Host Posture configuration.** `KnownHives` and `SyncAll()` now include `cloudsec_provider`, `cloudsec_policy`, `cloudsec_query`, `cloudsec_code_rule`, `mailsec_provider`, `mailsec_policy`, `dr-mail` and `host_posture_rule`. None of these records holds a credential: provider records hold only `hive://secret/<name>` references, which Hive enforces. The `secret` hive is synced before them, as before.

- **New permissions for the hives added to `KnownHives` and `SyncAll()`.** A "sync everything" run (`SyncAll()`, `SyncFetch`, `SyncPush`) now reads and writes the hives below. A key that predates this version lacks their permissions, and a full `SyncFetch` with such a key fails on the first hive it cannot read, unless `SyncOptions.SkipUnauthorizedHives` is set. With that option, unreadable hives are left out of the result and listed in `SyncFetchReport.SkippedHives`, with the missing permission when the API names one. Listing a hive's records needs its metadata permission (`.get.mtd`) and reading each record's data needs its `.get` permission; without the latter the record's data comes back `null`. Writing needs the set permission (plus `.set.mtd` where listed), and removing a record, which only a forced push does, needs the delete permission where one is listed. Where the read column lists a single permission (for example `cloudsec.get`), it covers both listing and reading data; where the write column lists no delete permission (for example `cloudsec.set`), the set permission also covers deletes.

  | Hive | Read (`SyncFetch`) | Write (`SyncPush`) |
  |---|---|---|
  | `cloudsec_provider` | `cloudsec_provider.get.mtd`, `cloudsec_provider.get` | `cloudsec_provider.set` (+ `cloudsec_provider.set.mtd`), `cloudsec_provider.del` |
  | `cloudsec_policy` | `cloudsec.get` | `cloudsec.set` |
  | `cloudsec_query` | `cloudsec.get` | `cloudsec.set` |
  | `cloudsec_code_rule` | `cloudsec.get` | `cloudsec.set` |
  | `mailsec_provider` | `mailsec_provider.get.mtd`, `mailsec_provider.get` | `mailsec_provider.set` (+ `mailsec_provider.set.mtd`), `mailsec_provider.del` |
  | `mailsec_policy` | `mailsec.get` | `mailsec.set` |
  | `dr-mail` | `mailsec.get` | `mailsec.set` |
  | `host_posture_rule` | `host_posture.get` | `host_posture.set` and `sensor.task` (removing a record needs only `host_posture.set`) |

  Some hives that were already in `KnownHives` before this changelog began follow the same rule, and a key made before they were added needs the same grants:

  | Hive | Read (`SyncFetch`) | Write (`SyncPush`) |
  |---|---|---|
  | `app_control_policy` | `app_control.get` | `app_control.set` |
  | `app_control_rule` | `app_control.get` | `app_control.set` |
  | `investigation_policy` | `investigation_policy.get.mtd`, `investigation_policy.get` | `investigation_policy.set` (+ `investigation_policy.set.mtd`), `investigation_policy.del` |
  | `investigation_plan` | `investigation_plan.get.mtd`, `investigation_plan.get` | `investigation_plan.set` (+ `investigation_plan.set.mtd`), `investigation_plan.del` |
  | `org_notes` | `org_notes.get.mtd`, `org_notes.get` | `org_notes.set` (+ `org_notes.set.mtd`), `org_notes.del` |
  | `sop` | `sop.get.mtd`, `sop.get` | `sop.set` (+ `sop.set.mtd`), `sop.del` |

  The `investigation_*` hives exist only in orgs where the Investigation Engine is enabled.

- **Hives are applied in a fixed order.** `syncHive` applies hives in `KnownHives` order, with any other hive after them by name. Map order used to decide which hive failed first and what was already written when it did. A product's provider records now come before the records that use them.

- **Tags Hive stamps are left out of sync.** Hive tags every `mailsec_provider` record `mailsec:provider:<provider>`. Sync no longer reads, exports or compares that tag, and never sends it. Before this, a connection written without the tag differed from the stored record on every sync and was rewritten each time.

- **Search API submission.** `limacharlie/search.go` adds the calls that start a search and read its pages, which the SDK previously had no way to do. `Organization.ListOpenQueries` and `Organization.GetSearchLimits` could already report on searches, but nothing could submit one.

  | Call | Endpoint |
  |---|---|
  | `InitiateSearch(req) (string, error)` | `POST /v1/search`, returns the query id |
  | `PollSearch(queryID, token) (*SearchPoll, error)` | `GET /v1/search/{queryId}`, one request |
  | `FetchSearchPage(ctx, queryID, token, opts) (*SearchPoll, error)` | polls one page to completion at the cadence the server advises |
  | `ExecuteSearch(ctx, req, opts, handler) error` | submits, then pages through to the end |
  | `CancelSearch(queryID) error` | `DELETE /v1/search/{queryId}` |
  | `ValidateSearch(req) (*SearchValidation, error)` | `POST /v1/search/validate` |

  Every call except `ExecuteSearch` has a `...WithContext` variant. The search host is resolved from the organization's URL map through `getServiceRoot("search")`, the same path the existing search calls use, and every request goes through the SDK's shared request layer, so JWT refresh, retry and error handling behave as they do everywhere else.

- **Searches are paginated by default.** A `SearchRequest` that leaves `Paginated` unset submits `"paginated": true`, and `ExecuteSearch` follows the continuation tokens to the last page, so a caller using it receives the whole result set. `WithPaginated(false)` asks for a single unpaginated response instead. A caller driving `PollSearch` or `FetchSearchPage` by hand follows `SearchPoll.NextToken()` itself.

- **Search types.** `SearchRequest`, `SearchMode` (`SearchModeInteractive`, `SearchModeBatch`), `SearchPoll` with a `NextToken()` helper, `SearchResultItem`, `SearchStats`, `SearchPartialInfo`, `SearchValidation`, `SearchExecuteOptions` and `SearchPageHandler`.

- **`SearchStats` reports what a page actually ran as**, through `SearchMode`, `PageSize` and `PaginatedByteCap`, alongside the scan counters. All three are absent, and so read as zero, for a search that does not paginate. `SearchStats.SearchMode` is the field to trust: a mode the server does not recognise, or declines for an organization, is treated as no mode so the organization's default decides, and nothing else says so.

- **`SearchPartialInfo` surfaces a page that is known to be missing data.** A partial page is a successful response, so a client that ignores the block under-reports silently. Its `Reasons` is an open set; treat an unrecognised value as an omission, never as no omission.

- **`CancelSearch` closes a documented gap.** `search_queries.go` already told readers to cancel a search with the search API's delete endpoint, and there was no method to do it with. A search that has already finished or expired answers 404, and the returned error carries that status (`errors.As` to a `RESTError`, then `StatusCode()`), so a caller that only wants the search stopped can treat it as done.

- **`ExecuteSearch` releases a search it stops reading.** Whenever it returns before the last page (the handler stopped, failed or panicked, a callback panicked, a page failed, the poll bound was reached, the context ended) it cancels the search server-side on a best-effort basis, so the search stops holding a concurrency slot. The cancel runs on its own five-second context that keeps the caller's context values. A search that ran to its last page is left alone.

- **Criteria that cannot describe a search are refused before anything is sent.** `InitiateSearch`, `ExecuteSearch` and `ValidateSearch` return an error, without a request, for an empty or blank query, a negative time, an end before the start, and a time past the year 5138, which is what a millisecond timestamp in a seconds field looks like. Without that check the server reads a millisecond value as seconds, searches a window thousands of years ahead and answers with no rows. Stream and mode values are not checked client-side, so a value the server adds later still reaches it.

- **Polling is bounded on both sides.** The server's suggested poll delay is honoured between the caller's `PollInterval` floor (500ms by default) and a one-minute ceiling, so a corrupt or very large suggestion cannot park a caller. `FetchSearchPage` reports its poll bound as soon as the last allowed poll comes back incomplete, without waiting out one more delay first.

- **`ExecuteSearch` cannot loop on one page.** A completed page whose continuation token is the token it was fetched with is handed to the handler, then reported as an error, because following it would fetch the same page forever.

- **Query ids address exactly one search.** `PollSearch` and `CancelSearch` escape the id as a single path segment, and refuse `.` and `..`, which URL normalization would resolve against the path to address a different endpoint.

- **End-to-end tests** in `limacharlie/search_e2e_test.go`, which exercise the Search calls against a live organization. `cloudbuild.yaml` sets `LC_SEARCH_E2E=1` next to the build's `_OID` and `_KEY`, so they run on every build, and passes `go test` an explicit `-timeout`. They run in parallel on one shared, once-authenticated organization, with concurrent searches capped at half the organization's concurrency limit (at most four), over two-hour windows (one settled hour for the cross-mode comparison). Each search is bounded at 90 seconds and every context ends before the `go test` deadline, so a hang fails fast and the server-side cancel still runs. Everywhere else they skip unless `LC_SEARCH_E2E` is set, because they start real, billed searches. A window with no events skips rather than fails. `LC_SEARCH_E2E_LOOKBACK_HOURS` and `LC_SEARCH_E2E_MAX_PAGES` size a run.

### Changed

- **`Sensor.Delete` documents the restore window.** A deleted sensor can be restored for 30 days after its deletion. After that the deletion is permanent, the sensor's tags are removed (except tags in the reserved `acl:` namespace) and the endpoint has to be enrolled again. `Delete` had no doc comment; it now says this. No behavior change.

- **A search submitted through this SDK asks for batch mode unless the caller says otherwise.** This is listed apart from the entry above because it is the one part of the new surface that decides something on the caller's behalf instead of passing their input through, and because it means the request this SDK sends is not the request a hand-written call with the same criteria would send.

  `POST /v1/search` treats `mode` as optional and resolves an absent one from the organization's own default. A `SearchRequest` with no mode set fills the field in with `"batch"` rather than leaving it out. The reasoning is the audience: what calls a Go SDK is a program that reads every page and pays a fixed cost per round trip, not a person watching one page at a time.

  **Nobody reads different data.** The result set and its ordering are identical under either mode. What moves is where one page ends and the next begins. Code that cares about page boundaries will see different numbers for the same query: a caller sizing a buffer per page, metering progress per page, or running a per-page timeout tuned to the other shape.

  To send no `mode` field at all, which is what an SDK without the field would have sent and what leaves the organization's own default in charge, call `SearchRequest.WithoutMode()`:

  ```go
  req := limacharlie.SearchRequest{
      Query:     "* | NEW_PROCESS | *",
      StartTime: start.Unix(),
      EndTime:   end.Unix(),
  }.WithoutMode()
  ```

  `WithoutMode()` and `WithMode(SearchModeInteractive)` are not two spellings of one request. The server resolves the mode in the order: a server-side override, then the mode in the submission, then the organization's default. An explicit mode therefore overrides that organization default, and an absent one lets it apply. A caller that wants the organization's setting honoured must use `WithoutMode()`, not an explicit interactive.

  `SearchRequest.Mode` is a `*SearchMode` to carry those three states: `nil` submits batch, a pointer to a mode submits that mode, and a pointer to the empty `SearchMode` submits no field. Use `WithMode` and `WithoutMode` rather than taking the address of a local.

### Fixed

- **`SelectorSIDs.MatchedCount` is documented as what the server returns.** The docs said it was the size of the whole match set, greater than `len(SIDs)` when `Truncated` is true. The server returns `len(SIDs)`: it stops resolving once it has proven that more than `Limit` sensors match, so the total is never computed, and `Truncated` is what reports that more matched. `MockServer` now answers the same way, so a test against the mock no longer sees a count the real server never sends.

- **`Dict` decodes every number `encoding/json` decodes.** A number written with an exponent (`1e-07`, `2E+21`), or an integer outside both 64-bit ranges, failed the decode of the whole response it arrived in. It now decodes as a `float64`. Integers that fit are still typed exactly, as `uint64` when non-negative and `int64` when negative. This matters most for Search result rows, which are `Dict`s holding arbitrary event bodies, but applies to every `Dict` and to `UnmarshalCleanJSON`.

Workflows fleet recovery now preserves committed Hive receipts, supports discovery baselines, reconciliation without new writes, dispatch deadlines, and bounded snapshot health coverage. Direct candidate writes require an expected write version; reviewed policy approvals include the same precondition.
