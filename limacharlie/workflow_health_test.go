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

func TestWorkflowHealthRequiresCompleteSnapshot(t *testing.T) {
	for _, fault := range []string{"valid", "partial_watermark", "missing_watermark", "snapshot_changed", "wrong_window", "old_row", "future_row", "duplicate", "wrong_release"} {
		t.Run(fault, func(t *testing.T) {
			f, stores, approvals := fleetFixture(t, 2)
			s := stores[workflowTestOID(1)]
			opts := fleetOptions(t, f, approvals)
			_, err := f.Promote(t.Context(), "pilot", opts)
			require.NoError(t, err)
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
				page := testHealthPage(in, nil, "next")
				if calls == 1 {
					if fault == "partial_watermark" {
						page.CoveredThroughMS = in.UntilMS
					}
					return workflowResponse(200, page)
				}
				run := wf.Run{RunID: oldArtifact, Workflow: in.Workflow, ReleaseSHA256: in.ReleaseSHA256, ArtifactSHA256: newArtifact, BindingsSHA256: s.after.BindingsSHA256, Revision: "1", State: "completed", CreatedMS: in.UntilMS - 1}
				page = testHealthPage(in, []wf.Run{run}, "")
				switch fault {
				case "missing_watermark":
					page.CoveredThroughMS = 0
				case "snapshot_changed":
					page.SnapshotAt = time.UnixMilli(int64(in.UntilMS) + 1).Format(time.RFC3339Nano)
				case "wrong_window":
					page.FromMS++
				case "old_row":
					page.Items[0].CreatedMS = in.FromMS - 1
				case "future_row":
					page.Items[0].CreatedMS = in.UntilMS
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
