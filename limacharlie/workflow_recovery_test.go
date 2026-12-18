package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func fleetOptions(t *testing.T, f *WorkflowFleet, a map[string]WorkflowApproval) WorkflowFleetOptions {
	t.Helper()
	p, e := f.Freeze(t.Context(), a)
	require.NoError(t, e)
	prior := map[string]WorkflowOrgChange{}
	return WorkflowFleetOptions{Mode: WorkflowFleetExecute, OperationID: "delivery", Plan: p, PlanSHA256: p.SHA256, Prior: prior, Checkpoint: func(c WorkflowOrgChange) error {
		b, e := json.Marshal(c)
		if e != nil {
			return e
		}
		var saved WorkflowOrgChange
		if e = json.Unmarshal(b, &saved); e != nil {
			return e
		}
		prior[c.OID] = saved
		return nil
	}}
}

func TestWorkflowCurrentAndEligibility(t *testing.T) {
	for _, fault := range []string{"paused", "review", "fence", "revoked", "extra", "different_workflow", "old_proof", "recreated", "descendant", "switch_after_reconcile", "not_found", "conflict"} {
		t.Run(fault, func(t *testing.T) {
			f, stores, a := fleetFixture(t, 2)
			s := stores[workflowTestOID(1)]
			o := fleetOptions(t, f, a)
			var reconciled bool
			f.orgs[s.oid] = workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "/releases/current/") {
					if fault == "not_found" {
						return workflowResponse(404, `{"error_code":"not_found","retryable":false}`)
					}
					if fault == "conflict" {
						return workflowResponse(409, `{"error_code":"conflict","retryable":false}`)
					}
					if reconciled && fault == "switch_after_reconcile" {
						s.after.ProofSHA256 = oldArtifact
					}
				}
				resp, err := s.handle(r)
				if strings.HasSuffix(r.URL.Path, "/reconcile") {
					reconciled = true
				}
				if strings.HasSuffix(r.URL.Path, "/prepare") {
					switch fault {
					case "review":
						s.after.State = "prepared"
						s.after.Blockers = []string{"review_required"}
					case "fence":
						s.after.State = "blocked"
						s.after.Blockers = []string{"revoked"}
					case "extra":
						s.after.State = "blocked"
						s.after.Blockers = []string{"not_active", "review_required"}
					case "revoked":
						s.after.State = "revoked"
						s.after.Revision = "3"
					case "different_workflow":
						s.after.Workflow = "other"
					case "old_proof":
						s.before.ProofSHA256 = newArtifact
					case "recreated":
						s.before.ReleaseSHA256 = oldArtifact
					case "descendant":
						s.after.GrantCeilingSHA256 = oldArtifact
					}
				}
				return resp, err
			})
			if fault == "paused" {
				s.policy.Data["paused"] = true
				p := f.Plan(t.Context())
				require.True(t, p.Incomplete)
				require.Equal(t, "paused", p.Pages[0].Rows[0].CurrentState)
			}
			_, e := f.Promote(t.Context(), "pilot", o)
			require.Error(t, e)
			if fault == "switch_after_reconcile" {
				require.Equal(t, 1, s.writes)
			} else {
				require.Zero(t, s.writes)
			}
			require.False(t, o.Prior[s.oid].Reconciled)
		})
	}
}

func TestWorkflowStageWidePrepareBarrier(t *testing.T) {
	f, stores, a := fleetFixture(t, 3)
	pilot := stores[workflowTestOID(1)]
	pilot.policy.Data["owner"] = "operator"
	pilot.policy.Data["monitor"] = Dict{"failures": false, "slow_seconds": 10}
	o := fleetOptions(t, f, a)
	_, e := f.Promote(t.Context(), "pilot", o)
	require.NoError(t, e)
	fail := stores[workflowTestOID(3)]
	f.orgs[fail.oid] = workflowTestOrg(fail.oid, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/prepare") {
			return workflowResponse(409, `{"error_code":"conflict","retryable":false}`)
		}
		return fail.handle(r)
	})
	_, e = f.Promote(t.Context(), "all", o)
	require.ErrorIs(t, e, ErrWorkflowStageBlocked)
	require.Zero(t, stores[workflowTestOID(2)].writes)
	require.Zero(t, fail.writes)
	_, e = f.Rollback(t.Context(), []string{pilot.oid}, o)
	require.NoError(t, e)
	require.Equal(t, "operator", pilot.policy.Data["owner"])
	require.True(t, workflowEqual(pilot.policy.Data["monitor"], Dict{"failures": false, "slow_seconds": 10}))
	_, e = f.Promote(t.Context(), "pilot", o)
	require.ErrorIs(t, e, ErrWorkflowPlanChanged)
}

func TestWorkflowCheckpointBeforeSave(t *testing.T) {
	for _, step := range []string{"initial", "prepare_intent", "prepared", "policy_intent", "policy_acknowledged", "policy_verified", "reconcile_intent", "verified"} {
		t.Run(step, func(t *testing.T) {
			f, stores, a := fleetFixture(t, 2)
			s := stores[workflowTestOID(1)]
			o := fleetOptions(t, f, a)
			save := o.Checkpoint
			stop := errors.New("disk failure")
			o.Checkpoint = func(c WorkflowOrgChange) error {
				if step == "initial" || c.Step == step {
					return stop
				}
				return save(c)
			}
			_, e := f.Promote(t.Context(), "pilot", o)
			require.ErrorIs(t, e, stop)
			if step == "initial" || step == "prepare_intent" || step == "prepared" || step == "policy_intent" {
				require.Zero(t, s.writes)
			}
			o.Checkpoint = save
			h, e := f.CheckHealth(t.Context(), "pilot", o)
			require.NoError(t, e)
			require.False(t, h.Passed)
			_, e = f.Promote(t.Context(), "pilot", o)
			require.NoError(t, e)
			require.Equal(t, 1, s.writes)
			c := o.Prior[s.oid]
			require.True(t, c.Reconciled)
			require.Equal(t, step != "policy_acknowledged", c.PolicyWritten)
			require.Equal(t, step == "policy_acknowledged", c.Unattributed)
		})
	}
}

func TestWorkflowAmbiguousNeverOwnsRollback(t *testing.T) {
	for _, soak := range []bool{false, true} {
		f, stores, a := fleetFixture(t, 2)
		if !soak {
			f.rollout.Stages[0].Health = nil
		}
		s := stores[workflowTestOID(1)]
		o := fleetOptions(t, f, a)
		s.lose = true
		_, e := f.Promote(t.Context(), "pilot", o)
		require.Error(t, e)
		require.True(t, o.Prior[s.oid].Unknown)
		s.lose = false
		_, e = f.Promote(t.Context(), "all", o)
		require.ErrorIs(t, e, ErrWorkflowStageBlocked)
		require.Zero(t, stores[workflowTestOID(2)].writes)
		dry := o
		dry.Mode = WorkflowFleetDryRun
		dry.OperationID = "different"
		_, e = f.Promote(t.Context(), "pilot", dry)
		require.ErrorIs(t, e, ErrWorkflowPlanChanged)
		dry.OperationID = o.OperationID
		preview, e := f.Promote(t.Context(), "pilot", dry)
		require.Error(t, e)
		require.True(t, preview.Changes[0].Unknown)
		require.True(t, preview.Changes[0].DryRun)
		require.False(t, preview.Changes[0].PolicyWritten)
		dry.Prior = map[string]WorkflowOrgChange{s.oid: preview.Changes[0]}
		_, e = f.Rollback(t.Context(), []string{s.oid}, dry)
		require.ErrorIs(t, e, ErrWorkflowPlanChanged)
		_, e = f.Promote(t.Context(), "pilot", o)
		require.NoError(t, e)
		require.True(t, o.Prior[s.oid].Unattributed)
		require.True(t, o.Prior[s.oid].Reconciled)
		_, e = f.Rollback(t.Context(), []string{s.oid}, o)
		require.ErrorIs(t, e, ErrWorkflowPlanChanged)
		require.Equal(t, 1, s.writes)
	}
}

func TestWorkflowRollbackSourceRecovery(t *testing.T) {
	for _, fault := range []string{"response", "readback", "checkpoint", "metadata"} {
		t.Run(fault, func(t *testing.T) {
			f, stores, a := fleetFixture(t, 2)
			s := stores[workflowTestOID(1)]
			o := fleetOptions(t, f, a)
			_, e := f.Promote(t.Context(), "pilot", o)
			require.NoError(t, e)
			save := o.Checkpoint
			o.Checkpoint = func(c WorkflowOrgChange) error {
				if c.Step == "source_acknowledged" && fault == "checkpoint" {
					return errors.New("not durable")
				}
				if c.Step == "source_acknowledged" && fault == "readback" {
					s.failReadback = true
				}
				return save(c)
			}
			s.lose = fault == "response" || fault == "metadata"
			_, e = f.Rollback(t.Context(), []string{s.oid}, o)
			require.Error(t, e)
			require.Equal(t, 2, s.writes)
			o.Checkpoint = save
			s.lose = false
			s.failReadback = false
			if fault == "metadata" {
				s.source.UsrMtd.Comment = "independent"
				for range 2 {
					_, e = f.Rollback(t.Context(), []string{s.oid}, o)
					require.Error(t, e)
					require.Equal(t, 2, s.writes)
				}
				return
			}
			_, e = f.Rollback(t.Context(), []string{s.oid}, o)
			require.NoError(t, e)
			require.Equal(t, 3, s.writes)
			require.Equal(t, WorkflowOutcomeRollback, o.Prior[s.oid].Outcome)
		})
	}
}

func TestWorkflowRetryExactKey(t *testing.T) {
	for _, endpoint := range []string{"prepare", "reconcile"} {
		f, stores, a := fleetFixture(t, 2)
		s := stores[workflowTestOID(1)]
		o := fleetOptions(t, f, a)
		var keys []string
		f.orgs[s.oid] = workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/"+endpoint) {
				c := o.Prior[s.oid]
				key := c.PrepareKey
				if endpoint == "reconcile" {
					key = c.ReconcileKey
				}
				keys = append(keys, key)
				if len(keys) == 1 {
					return workflowResponse(503, `{"error_code":"unavailable","retryable":true}`)
				}
			}
			return s.handle(r)
		})
		_, e := f.Promote(t.Context(), "pilot", o)
		require.Error(t, e)
		require.True(t, o.Prior[s.oid].Unknown)
		require.Len(t, keys, 1)
		_, e = f.Promote(t.Context(), "pilot", o)
		require.NoError(t, e)
		require.Len(t, keys, 2)
		require.NotEmpty(t, keys[0])
		require.Equal(t, keys[0], keys[1])
		require.Equal(t, 1, s.writes)
	}
}

func TestWorkflowPlanAndHealthPresence(t *testing.T) {
	f, stores, a := fleetFixture(t, 2)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p := f.Plan(ctx)
	require.True(t, p.Incomplete)
	require.Equal(t, "cancelled", p.Error)
	s := stores[workflowTestOID(1)]
	target := f.targets[s.oid]
	target.PreviousReleaseSHA256 = newArtifact
	target.ExpectedGrantCeilingSHA256 = oldArtifact
	f.targets[s.oid] = target
	p = f.Plan(t.Context())
	row := p.Pages[0].Rows[0]
	require.Equal(t, "conflict", row.Blocker)
	require.Equal(t, workflowPin(&s.before), row.Previous)
	require.Equal(t, oldArtifact, row.Desired.GrantCeilingSHA256)
	require.True(t, row.PreparationUnverified)
	require.Zero(t, s.prepares)
	_, e := f.Freeze(t.Context(), a)
	require.Error(t, e)
	spec := fmt.Sprintf("version: 2\nworkflow: triage\nartifact_sha256: %s\nstages:\n - name: pilot\n   orgs: [%s]\n   profile: default\n   previous_artifact_sha256: %s\n   health: {window: 1h", newArtifact, s.oid, oldArtifact)
	_, e = ParseWorkflowRollout([]byte(spec+"}"), nil)
	require.Error(t, e)
	_, e = ParseWorkflowRollout([]byte(spec+", min_runs: 0}"), nil)
	require.NoError(t, e)
}

func TestWorkflowHealthClockAndPages(t *testing.T) {
	f, stores, a := fleetFixture(t, 2)
	s := stores[workflowTestOID(1)]
	o := fleetOptions(t, f, a)
	_, e := f.Promote(t.Context(), "pilot", o)
	require.NoError(t, e)
	s.deny = true // health only needs read access
	clock := time.Now()
	o.Now = func() time.Time { return clock }
	for _, tc := range []struct {
		skew  int
		state string
		pass  bool
	}{{-2, "completed", true}, {2, "completed", false}, {2, "failed", false}, {60, "completed", false}} {
		f.orgs[s.oid] = workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/releases/current/") {
				clock = clock.Add(time.Second)
			}
			if strings.HasSuffix(r.URL.Path, "/runs/observe") {
				run := wf.Run{RunID: oldArtifact, Workflow: "triage", State: tc.state, Revision: "1", CreatedMS: uint64(clock.Add(time.Duration(tc.skew) * time.Second).UnixMilli()), ReleaseSHA256: s.after.ReleaseSHA256, ArtifactSHA256: newArtifact, BindingsSHA256: s.after.BindingsSHA256}
				var in wf.ObserveRunsRequest
				_ = json.NewDecoder(r.Body).Decode(&in)
				return workflowResponse(200, testHealthPage(in, []wf.Run{run}, "", clock))
			}
			return s.handle(r)
		})
		h, e := f.CheckHealth(t.Context(), "pilot", o)
		require.NoError(t, e)
		require.Equal(t, tc.pass, h.Passed)
	}
	f.orgs[s.oid] = workflowTestOrg(s.oid, s.handle)
	f.rollout.Stages[0].Health.MaxPages = 1
	h, e := f.CheckHealth(t.Context(), "pilot", o)
	require.NoError(t, e)
	require.False(t, h.Passed)
	require.Equal(t, "incomplete", h.Orgs[0].Error)
}

func TestWorkflowImportAndStageRecovery(t *testing.T) {
	for _, fault := range []string{"refused", "lost", "importing_expired", "expired", "accepted_expired", "retired", "failed", "baseline", "source_ack", "source_deny", "target_deny"} {
		t.Run(fault, func(t *testing.T) {
			b, e := wf.Decode[wf.Bundle](decisionPackage)
			require.NoError(t, e)
			digest, _ := wf.Digest(b.Manifest)
			srcID := workflowTestOID(42)
			s := newFleetStore(testOID, &atomic.Int64{}, &atomic.Int64{})
			s.source.Data["candidate_artifact_sha256"] = oldArtifact
			s.after = testRelease(testOID, digest)
			offer := wf.Transfer{SourceOID: srcID, TargetOID: testOID, TransferID: oldArtifact, ArtifactSHA256: digest, State: "offered", ExpiresAtMS: uint64(time.Now().Add(time.Hour).UnixMilli())}
			var exports, imports, polls int
			var keys []string
			installed := false
			pkg := wf.Artifact{Manifest: b.Manifest, ArtifactSHA256: digest, ProvenanceSHA256: oldArtifact}
			source := workflowTestOrg(srcID, func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/v1/who":
					perms := []string{"workflow.get", "workflow.package.distribute"}
					if fault == "source_deny" {
						perms = perms[:1]
					}
					return workflowResponse(200, Dict{"orgs": []string{srcID}, "perms": perms})
				case strings.HasSuffix(r.URL.Path, "/export"):
					exports++
					if exports > 1 {
						offer.TransferID = newArtifact
					}
					return workflowResponse(202, offer)
				}
				return workflowResponse(200, pkg)
			})
			dest := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/v1/who" && fault != "target_deny":
					return workflowResponse(200, Dict{"orgs": []string{testOID}, "perms": []string{"workflow.get", "workflow_policy.get", "workflow_policy.set", "workflow.set", "workflow.set.mtd", "workflow.package.distribute"}})
				case strings.HasSuffix(r.URL.Path, "/packages/"+digest):
					if installed {
						return workflowResponse(200, pkg)
					}
					return workflowResponse(404, "{}")
				case strings.HasSuffix(r.URL.Path, "/packages/import"):
					imports++
					var in wf.ImportPackageRequest
					if e := json.NewDecoder(r.Body).Decode(&in); e != nil {
						return nil, e
					}
					keys = append(keys, in.IdempotencyKey)
					if imports == 1 {
						if fault == "lost" || fault == "importing_expired" {
							return nil, errors.New("dropped")
						}
						return workflowResponse(429, `{"error_code":"budget_exceeded","retryable":true}`)
					}
					v := offer
					v.State = "queued"
					return workflowResponse(202, v)
				case strings.Contains(r.URL.Path, "/transfers/"):
					polls++
					if imports == 1 {
						return workflowResponse(404, "{}")
					}
					v := offer
					switch {
					case fault == "accepted_expired" && polls <= 2:
						v.State = "building"
						return workflowResponse(200, v)
					case fault == "retired":
						return workflowResponse(403, "{}")
					case fault == "failed" && polls == 1:
						v.State = "failed"
						return workflowResponse(200, v)
					}
					v.State = "completed"
					installed = true
					return workflowResponse(200, v)
				}
				return s.handle(r)
			})
			f, e := NewWorkflowFleet(WorkflowRollout{Version: 2, Workflow: "triage", ArtifactSHA256: digest, Stages: []WorkflowRolloutStage{{Name: "pilot", Orgs: []string{testOID}, Profile: "default", PreviousArtifactSHA256: oldArtifact}}}, map[string]*Organization{testOID: dest})
			require.NoError(t, e)
			prior := map[string]WorkflowOrgChange{}
			o := WorkflowFleetOptions{OperationID: "stage", Mode: WorkflowFleetDryRun, Prior: prior, Checkpoint: func(c WorkflowOrgChange) error { prior[c.OID] = c; return nil }}
			_, e = f.Stage(t.Context(), "pilot", source, o)
			require.Zero(t, exports)
			require.Empty(t, prior)
			if strings.HasSuffix(fault, "deny") {
				require.Error(t, e)
				return
			}
			require.NoError(t, e)
			o.Mode = WorkflowFleetExecute
			_, e = f.Stage(t.Context(), "pilot", source, o)
			require.Error(t, e)
			c := prior[testOID]
			require.Equal(t, oldArtifact, c.TransferID)
			if fault == "baseline" {
				s.source.UsrMtd.Comment = "human edit"
				s.source.SysMtd.Etag = "independent"
				for range 2 {
					_, e = f.Stage(t.Context(), "pilot", source, o)
					require.Error(t, e)
					require.Equal(t, "source", prior[testOID].WorkflowETag)
					require.Equal(t, oldArtifact, prior[testOID].TransferID)
				}
				require.Zero(t, s.writes)
				require.Equal(t, 1, imports)
				return
			}
			if fault == "expired" || fault == "importing_expired" {
				c.TransferExpiryMS = 1
				prior[testOID] = c
			}
			_, e = f.Stage(t.Context(), "pilot", source, o)
			require.ErrorIs(t, e, ErrWorkflowIncomplete)
			require.Equal(t, 2, imports)
			if fault == "expired" || fault == "importing_expired" {
				require.Equal(t, 2, exports)
				require.NotEqual(t, keys[0], keys[1])
			} else {
				require.Equal(t, 1, exports)
				require.Equal(t, keys[0], keys[1])
			}
			switch fault {
			case "accepted_expired", "retired":
				c = prior[testOID]
				require.Equal(t, "accepted", c.TransferState)
				offer.ExpiresAtMS = 1
				c.TransferExpiryMS = offer.ExpiresAtMS
				prior[testOID] = c
				for _, src := range []*Organization{source, nil} {
					_, e = f.Stage(t.Context(), "pilot", src, o)
					if fault == "retired" {
						require.ErrorIs(t, e, ErrWorkflowStageBlocked)
					} else {
						require.ErrorIs(t, e, ErrWorkflowIncomplete)
					}
					require.Equal(t, c.TransferKey, prior[testOID].TransferKey)
					require.Equal(t, c.TransferID, prior[testOID].TransferID)
					require.Equal(t, "accepted", prior[testOID].TransferState)
					require.Zero(t, s.writes)
				}
				require.Equal(t, 2, polls)
				require.Equal(t, 1, exports)
				require.Equal(t, 2, imports)
				if fault == "retired" {
					installed = true
				}
			case "failed":
				_, e = f.Stage(t.Context(), "pilot", source, o)
				require.ErrorIs(t, e, ErrWorkflowIncomplete)
				require.Equal(t, 2, exports)
				require.Equal(t, 3, imports)
				require.NotEqual(t, keys[1], keys[2])
				require.Equal(t, newArtifact, prior[testOID].TransferID)
			case "source_ack":
				s.lose = true
				_, e = f.Stage(t.Context(), "pilot", nil, o)
				require.Error(t, e)
				s.lose = false
			}
			_, e = f.Stage(t.Context(), "pilot", nil, o)
			require.NoError(t, e)
			require.Equal(t, 1, s.writes)
			require.Equal(t, WorkflowOutcomePrepared, prior[testOID].Outcome)
		})
	}
}

func TestWorkflowUnchangedReleaseNeedsExecutionReceipt(t *testing.T) {
	f, stores, a := fleetFixture(t, 2)
	s := stores[workflowTestOID(1)]
	s.after = s.before
	s.source.Data["candidate_artifact_sha256"] = oldArtifact
	f.rollout.ArtifactSHA256 = oldArtifact
	other := stores[workflowTestOID(2)]
	other.after = other.before
	other.source.Data["candidate_artifact_sha256"] = oldArtifact
	for id, store := range stores {
		approval := a[id]
		approval.ReleaseSHA256 = store.before.ReleaseSHA256
		a[id] = approval
	}
	f, e := NewWorkflowFleet(f.rollout, f.orgs)
	require.NoError(t, e)
	o := fleetOptions(t, f, a)
	h, e := f.CheckHealth(t.Context(), "pilot", o)
	require.NoError(t, e)
	require.False(t, h.Passed)
	r, e := f.Promote(t.Context(), "pilot", o)
	require.NoError(t, e)
	require.Equal(t, WorkflowOutcomeUnchanged, r.Changes[0].Outcome)
	require.True(t, r.Changes[0].Reconciled)
	require.False(t, r.Changes[0].PolicyWritten)
	require.Zero(t, s.writes)
	_, e = f.Rollback(t.Context(), []string{s.oid}, o)
	require.ErrorIs(t, e, ErrWorkflowPlanChanged)
}

func TestWorkflowCASIntentRechecksAfterStorage(t *testing.T) {
	f, stores, a := fleetFixture(t, 2)
	s := stores[workflowTestOID(1)]
	o := fleetOptions(t, f, a)
	save := o.Checkpoint
	o.Checkpoint = func(c WorkflowOrgChange) error {
		if c.Step == "policy_intent" {
			s.before.State = "revoked"
			s.before.Revision = "3"
		}
		return save(c)
	}
	_, e := f.Promote(t.Context(), "pilot", o)
	require.Error(t, e)
	require.Zero(t, s.writes)
}

func TestWorkflowFirstPinAndStandalonePrepareRetry(t *testing.T) {
	f, stores, approvals := fleetFixture(t, 2)
	s := stores[workflowTestOID(1)]
	a := approvals[s.oid]
	a.PolicyETag = "0"
	a.ExpectedVersion = ""
	s.policy.SysMtd.WriteVersion = ""
	s.policy.SysMtd.Etag = "0"
	var keys []string
	org := workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/prepare") {
			var in wf.PrepareReleaseRequest
			if e := json.NewDecoder(r.Body).Decode(&in); e != nil {
				return nil, e
			}
			keys = append(keys, in.IdempotencyKey)
			if len(keys) == 1 {
				return nil, errors.New("lost")
			}
			v := s.after
			v.State = "prepared"
			v.PolicyEtag = in.PolicyEtag
			return workflowResponse(200, v)
		}
		if r.Method == "POST" && strings.Contains(r.URL.Path, "/workflow_policy/") {
			s.policy.SysMtd.Etag = "create-only: the record must not exist"
		}
		return s.handle(r)
	})
	err := org.WorkflowPinPolicy(t.Context(), f.rollout.Workflow, s.after.Policy, a, nil)
	var failure *WorkflowError
	require.ErrorAs(t, err, &failure)
	require.True(t, failure.Unknown)
	require.Equal(t, "prepare_release", failure.Operation)
	a.PrepareKey = failure.IdempotencyKey
	require.NotEmpty(t, a.PrepareKey)
	err = org.WorkflowPinPolicy(t.Context(), f.rollout.Workflow, s.after.Policy, a, nil)
	require.NoError(t, err)
	require.Equal(t, keys[0], keys[1])
	require.Equal(t, 1, s.writes)
}

func TestWorkflowHealthMinimumAndMissingReceipt(t *testing.T) {
	f, stores, approvals := fleetFixture(t, 2)
	s := stores[workflowTestOID(1)]
	o := fleetOptions(t, f, approvals)
	_, err := f.Promote(t.Context(), "pilot", o)
	require.NoError(t, err)
	etag := s.policy.SysMtd.Etag

	f.orgs[s.oid] = workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/runs/observe") {
			var in wf.ObserveRunsRequest
			_ = json.NewDecoder(r.Body).Decode(&in)
			return workflowResponse(200, testHealthPage(in, nil, "", time.Now()))
		}
		return s.handle(r)
	})
	h, err := f.CheckHealth(t.Context(), "pilot", o)
	require.NoError(t, err)
	require.False(t, h.Passed)
	require.Equal(t, "health_gate", h.Orgs[0].Error)
	require.Equal(t, 1, h.Orgs[0].Pages)
	require.Zero(t, h.Orgs[0].Total)

	f.orgs[s.oid] = workflowTestOrg(s.oid, s.handle)
	h, err = f.CheckHealth(t.Context(), "pilot", o)
	require.NoError(t, err)
	require.True(t, h.Passed)
	require.Equal(t, s.after.ReleaseSHA256, h.Orgs[0].ReleaseSHA256)
	require.Equal(t, 2, h.Orgs[0].Pages)
	require.Equal(t, 1, h.Orgs[0].Total)
	require.Equal(t, map[string]int{"completed": 1}, h.Orgs[0].States)
	require.Zero(t, h.Orgs[0].Bad)
	require.Zero(t, h.Orgs[0].Unknown)

	missing := o
	missing.Prior = map[string]WorkflowOrgChange{}
	_, err = f.Rollback(t.Context(), []string{s.oid}, missing)
	require.ErrorIs(t, err, ErrWorkflowPlanChanged)
	require.Equal(t, etag, s.policy.SysMtd.Etag)
	require.Equal(t, 1, s.writes)
}
