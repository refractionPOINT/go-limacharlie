package limacharlie

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowHealthWindowIsExact(t *testing.T) {
	for _, window := range []string{"5s", "10s", "30s", "1m", "5m", "15m", "30m", "1h", "24h", "7d", "30d"} {
		t.Run(window, func(t *testing.T) {
			f, stores, approvals := fleetFixture(t, 2)
			r := f.Rollout()
			r.Stages[0].Health.Window = window
			var err error
			f, err = NewWorkflowFleet(r, f.orgs)
			require.NoError(t, err)
			s := stores[workflowTestOID(1)]
			s.policy.SysMtd.LastMod = time.Now().Add(-31 * 24 * time.Hour).UnixMilli()
			opts := fleetOptions(t, f, approvals)
			_, err = f.Promote(t.Context(), "pilot", opts)
			require.NoError(t, err)
			var request wf.ObserveRunsRequest
			f.orgs[s.oid] = workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/runs/observe") {
					return s.handle(r)
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					return nil, err
				}
				return workflowResponse(200, testHealthPage(request, nil, "", time.Now()))
			})
			health, err := f.CheckHealth(t.Context(), "pilot", opts)
			require.NoError(t, err)
			require.False(t, health.Passed) // A shorter window never bypasses MinRuns.
			require.Equal(t, "health_gate", health.Orgs[0].Error)
			require.Equal(t, uint64(r.Stages[0].Health.duration().Milliseconds()), request.WindowMS)
			require.Zero(t, request.FromMS)
			require.Zero(t, request.UntilMS)
			require.Positive(t, health.Orgs[0].CoveredThroughMS)
		})
	}
	f, _, _ := fleetFixture(t, 2)
	for _, window := range []string{"", "0s", "1s", "-5s", "5.0s", "5S", "31d", "999999999999h"} {
		r := f.Rollout()
		r.Stages[0].Health.Window = window
		require.ErrorIs(t, r.Validate(), ErrWorkflowRequest, window)
	}
}

func TestWorkflowHealthRequiresCompleteSnapshot(t *testing.T) {
	for _, fault := range []string{"valid", "partial_watermark", "missing_watermark", "snapshot_changed", "wrong_window", "old_row", "future_row", "duplicate", "wrong_release"} {
		t.Run(fault, func(t *testing.T) {
			f, stores, approvals := fleetFixture(t, 2)
			s := stores[workflowTestOID(1)]
			opts := fleetOptions(t, f, approvals)
			_, err := f.Promote(t.Context(), "pilot", opts)
			require.NoError(t, err)
			calls := 0
			serverSnapshot := time.Now()
			f.orgs[s.oid] = workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/runs/observe") {
					return s.handle(r)
				}
				calls++
				var in wf.ObserveRunsRequest
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					return nil, err
				}
				page := testHealthPage(in, nil, "next", serverSnapshot)
				if calls == 1 {
					if fault == "partial_watermark" {
						page.CoveredThroughMS = page.UntilMS
					}
					return workflowResponse(200, page)
				}
				run := wf.Run{RunID: oldArtifact, Workflow: in.Workflow, ReleaseSHA256: in.ReleaseSHA256, ArtifactSHA256: newArtifact, BindingsSHA256: s.after.BindingsSHA256, Revision: "1", State: "completed", CreatedMS: page.UntilMS - 1}
				page = testHealthPage(in, []wf.Run{run}, "", serverSnapshot)
				switch fault {
				case "missing_watermark":
					page.CoveredThroughMS = 0
				case "snapshot_changed":
					page.SnapshotAt = time.UnixMilli(int64(page.UntilMS) + 1).Format(time.RFC3339Nano)
				case "wrong_window":
					page.FromMS++
				case "old_row":
					page.Items[0].CreatedMS = page.FromMS - 1
				case "future_row":
					page.Items[0].CreatedMS = page.UntilMS
				case "duplicate":
					page.Items = append(page.Items, run)
				case "wrong_release":
					page.Items[0].ReleaseSHA256 = oldArtifact
				}
				return workflowResponse(200, page)
			})
			health, err := f.CheckHealth(t.Context(), "pilot", opts)
			require.NoError(t, err)
			require.Equal(t, fault == "valid", health.Passed)
			if fault == "valid" {
				require.Positive(t, health.Orgs[0].CoveredThroughMS)
				require.Equal(t, 1, health.Orgs[0].Total)
			}
			require.LessOrEqual(t, calls, 2)
		})
	}
}

func TestWorkflowHealthUsesServerWindowWithClockSkew(t *testing.T) {
	for _, skew := range []time.Duration{-2 * time.Second, 2 * time.Second} {
		for _, soaked := range []bool{false, true} {
			t.Run(skew.String()+"/"+map[bool]string{true: "soaked", false: "new_policy"}[soaked], func(t *testing.T) {
				f, stores, approvals := fleetFixture(t, 2)
				s := stores[workflowTestOID(1)]
				opts := fleetOptions(t, f, approvals)
				_, err := f.Promote(t.Context(), "pilot", opts)
				require.NoError(t, err)
				f.rollout.Stages[0].Health.Window = "5s"
				server := time.Now()
				opts.Now = func() time.Time { return time.Now().Add(skew) }
				if !soaked {
					s.policy.SysMtd.LastMod = server.Add(-4 * time.Second).UnixMilli()
				}
				calls := 0
				f.orgs[s.oid] = workflowTestOrg(s.oid, func(r *http.Request) (*http.Response, error) {
					if !strings.HasSuffix(r.URL.Path, "/runs/observe") {
						return s.handle(r)
					}
					calls++
					var in wf.ObserveRunsRequest
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						return nil, err
					}
					if in.FromMS != 0 || in.UntilMS != 0 || in.WindowMS != 5000 {
						return workflowResponse(400, `{"error_code":"invalid_request","retryable":false}`)
					}
					if calls == 1 {
						return workflowResponse(200, testHealthPage(in, nil, "next", server))
					}
					run := wf.Run{RunID: oldArtifact, Workflow: in.Workflow, ReleaseSHA256: in.ReleaseSHA256, ArtifactSHA256: newArtifact, BindingsSHA256: s.after.BindingsSHA256, Revision: "1", State: "completed", CreatedMS: uint64(server.Add(-time.Second).UnixMilli())}
					return workflowResponse(200, testHealthPage(in, []wf.Run{run}, "", server))
				})
				h, err := f.CheckHealth(t.Context(), "pilot", opts)
				require.NoError(t, err)
				require.Equal(t, soaked, h.Passed)
				require.Equal(t, server.UnixMilli(), h.Orgs[0].CoveredThroughMS)
				require.Equal(t, 2, calls)
				if !soaked {
					require.Equal(t, "soak_incomplete", h.Orgs[0].Error)
				}
			})
		}
	}
}
