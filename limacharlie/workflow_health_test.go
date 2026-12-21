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
			calls := 0
			serverSnapshot := time.Now()
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/runs/observe") {
					t.Fatalf("unexpected path %s", r.URL.Path)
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
				run := wf.Run{RunID: oldArtifact, Workflow: in.Workflow, ReleaseSHA256: in.ReleaseSHA256, ArtifactSHA256: newArtifact, BindingsSHA256: oldArtifact, Revision: "1", State: "completed", Trigger: "manual", CreatedMS: page.UntilMS - 1}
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
			err := org.WorkflowObserveRunsPages(t.Context(), wf.ObserveRunsRequest{Workflow: "triage", ReleaseSHA256: newArtifact, WindowMS: 5000}, 2, func(*wf.RunHealthPage) error { return nil })
			require.Equal(t, fault == "valid", err == nil)
			require.LessOrEqual(t, calls, 2)
		})
	}
}

func testHealthPage(in wf.ObserveRunsRequest, items []wf.Run, cursor string, snapshot time.Time) wf.RunHealthPage {
	if in.WindowMS > 0 {
		in.UntilMS = uint64(snapshot.UnixMilli())
		in.FromMS = in.UntilMS - in.WindowMS
	}
	if items == nil {
		items = []wf.Run{}
	}
	out := wf.RunHealthPage{Workflow: in.Workflow, ReleaseSHA256: in.ReleaseSHA256, FromMS: in.FromMS, UntilMS: in.UntilMS, SnapshotAt: snapshot.Format(time.RFC3339Nano), Items: items, Cursor: cursor}
	if cursor == "" {
		out.CoveredThroughMS = in.UntilMS
	}
	return out
}
