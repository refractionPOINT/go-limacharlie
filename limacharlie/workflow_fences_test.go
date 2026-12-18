package limacharlie

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowCommittedVersionOwnership(t *testing.T) {
	for _, timing := range []string{"after_ack", "before_rollback"} {
		t.Run(timing, func(t *testing.T) {
			f, stores, approvals := fleetFixture(t, 2)
			s := stores[workflowTestOID(1)]
			o := fleetOptions(t, f, approvals)
			save := o.Checkpoint
			o.Checkpoint = func(c WorkflowOrgChange) error {
				if timing == "after_ack" && c.Step == "policy_acknowledged" {
					require.NotNil(t, c.PolicyReceipt)
					// Independent identical write: same GUID, etag, timestamp,
					// contents and metadata, but a distinct server commit.
					s.policy.SysMtd.WriteVersion = "independent-identical-write"
				}
				return save(c)
			}
			r, err := f.Promote(t.Context(), "pilot", o)
			if timing == "after_ack" {
				require.Error(t, err)
				require.False(t, r.Complete())
			} else {
				require.NoError(t, err)
				require.True(t, r.Complete())
				s.policy.SysMtd.WriteVersion = "independent-identical-write"
			}
			_, err = f.Rollback(t.Context(), []string{s.oid}, o)
			require.Error(t, err)
			require.Equal(t, 1, s.writes)
			require.Equal(t, newArtifact, s.policy.Data["approved_artifact_sha256"])
		})
	}
}

func TestWorkflowReconcileOnlyDoesNotDispatch(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unsent_intent", true: "committed_lost_reply"}[committed], func(t *testing.T) {
			f, stores, approvals := fleetFixture(t, 3)
			o := fleetOptions(t, f, approvals)
			_, err := f.Promote(t.Context(), "pilot", o)
			require.NoError(t, err)
			s := stores[workflowTestOID(2)]
			other := stores[workflowTestOID(3)]
			interrupted := errors.New("stop after durable intent")
			save := o.Checkpoint
			o.Checkpoint = func(c WorkflowOrgChange) error {
				if err := save(c); err != nil {
					return err
				}
				if c.Step == "policy_intent" && !committed {
					return interrupted
				}
				return nil
			}
			s.lose = committed
			_, err = f.applyForTest(t, s.oid, o)
			require.Error(t, err)
			o.Checkpoint = save
			require.True(t, o.Prior[s.oid].PolicyAttempted)
			s.lose = false
			stores[workflowTestOID(1)].healthWrong = true
			writes, prepares := s.writes, s.prepares
			o.ReconcileOnly = true
			r, err := f.Promote(t.Context(), "all", o)
			require.Len(t, r.Changes, 1)
			require.Equal(t, s.oid, r.Changes[0].OID)
			require.Equal(t, writes, s.writes)
			require.Equal(t, prepares, s.prepares)
			require.Zero(t, other.writes)
			if committed {
				require.NoError(t, err)
				require.True(t, r.Changes[0].Reconciled)
				require.True(t, r.Changes[0].Unattributed)
				require.False(t, r.Changes[0].PolicyWritten)
			} else {
				require.Error(t, err)
				require.True(t, r.Changes[0].Unknown)
				require.True(t, r.Changes[0].PolicyAttempted)
			}
		})
	}
}

func (f *WorkflowFleet) applyForTest(t *testing.T, id string, opts WorkflowFleetOptions) (*WorkflowStageResult, error) {
	t.Helper()
	rows, err := f.verify(opts)
	require.NoError(t, err)
	r := &WorkflowStageResult{Stage: "all"}
	return r, f.apply(t.Context(), []string{id}, rows, opts, r, false)
}

func TestWorkflowDispatchDeadlineAfterCheckpoint(t *testing.T) {
	f, stores, approvals := fleetFixture(t, 2)
	o := fleetOptions(t, f, approvals)
	now := time.Now()
	o.Now = func() time.Time { return now }
	o.DispatchDeadline = now.Add(time.Minute)
	save := o.Checkpoint
	o.Checkpoint = func(c WorkflowOrgChange) error {
		if c.Step == "policy_intent" {
			now = o.DispatchDeadline
		}
		return save(c)
	}
	r, err := f.Promote(t.Context(), "pilot", o)
	require.Error(t, err)
	require.Equal(t, "health_expired", r.Changes[0].Error)
	require.Equal(t, "policy_refused", r.Changes[0].Step)
	require.False(t, r.Changes[0].Unknown)
	require.False(t, r.Changes[0].PolicyAttempted)
	require.Zero(t, stores[workflowTestOID(1)].writes)
}

func TestWorkflowStageDiscoveryDrift(t *testing.T) {
	for _, point := range []string{"before_stage", "after_source_intent", "after_source_acknowledged", "after_prepare_intent"} {
		t.Run(point, func(t *testing.T) {
			f, stores, _ := fleetFixture(t, 2)
			s := stores[workflowTestOID(1)]
			bundle, err := wf.Decode[wf.Bundle](decisionPackage)
			require.NoError(t, err)
			digest, err := wf.Digest(bundle.Manifest)
			require.NoError(t, err)
			for id, store := range stores {
				store.source.Data["candidate_artifact_sha256"] = oldArtifact
				store.after = testRelease(id, digest)
				f.orgs[id] = workflowTestOrg(id, func(r *http.Request) (*http.Response, error) {
					if strings.HasSuffix(r.URL.Path, "/packages/"+digest) {
						return workflowResponse(200, wf.Artifact{Manifest: bundle.Manifest, ArtifactSHA256: digest, ProvenanceSHA256: oldArtifact})
					}
					return store.handle(r)
				})
			}
			rollout := f.rollout
			rollout.ArtifactSHA256 = digest
			f, err = NewWorkflowFleet(rollout, f.orgs)
			require.NoError(t, err)
			p := f.Plan(t.Context())
			require.False(t, p.Incomplete)
			checkpoints := map[string]WorkflowOrgChange{}
			o := WorkflowFleetOptions{Mode: WorkflowFleetExecute, OperationID: "stage", StageBaseline: p, Prior: checkpoints}
			o.Checkpoint = func(c WorkflowOrgChange) error {
				checkpoints[c.OID] = c
				if point == "after_"+c.Step {
					if c.Step == "source_acknowledged" {
						s.source.SysMtd.WriteVersion = "other-source-write"
					} else {
						s.policy.SysMtd.WriteVersion = "other-policy-write"
					}
				}
				return nil
			}
			if point == "before_stage" {
				s.policy.SysMtd.WriteVersion = "other-policy-write"
			}
			r, err := f.Stage(t.Context(), "pilot", nil, o)
			require.Error(t, err)
			require.False(t, r.Complete())
			require.Zero(t, s.prepares)
			if point != "after_prepare_intent" && point != "after_source_acknowledged" {
				require.Zero(t, s.writes)
			} else {
				require.Equal(t, 1, s.writes)
			}
		})
	}
}

func TestWorkflowMissingWriteVersionStopsFleet(t *testing.T) {
	f, stores, approvals := fleetFixture(t, 2)
	stores[workflowTestOID(1)].policy.SysMtd.WriteVersion = ""
	_, err := f.Freeze(t.Context(), approvals)
	require.Error(t, err)
	for _, s := range stores {
		require.Zero(t, s.writes)
	}
}

func TestWorkflowReconcileOnlyPermissionLossKeepsIntent(t *testing.T) {
	f, stores, approvals := fleetFixture(t, 2)
	o := fleetOptions(t, f, approvals)
	s := stores[workflowTestOID(1)]
	s.lose = true
	_, err := f.Promote(t.Context(), "pilot", o)
	require.Error(t, err)
	o.ReconcileOnly = true
	f.orgs[s.oid] = workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/hive/") {
			return workflowResponse(403, "{}")
		}
		return s.handle(r)
	})
	r, err := f.Promote(t.Context(), "pilot", o)
	require.Error(t, err)
	require.True(t, r.Changes[0].Unknown)
	require.True(t, r.Changes[0].PolicyAttempted)
	require.Equal(t, 1, s.writes)
}
