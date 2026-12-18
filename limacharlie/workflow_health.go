package limacharlie

import (
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

func workflowHealthPage(p *wf.RunHealthPage, request wf.Object) bool {
	snapshot, err := time.Parse(time.RFC3339Nano, p.SnapshotAt)
	if err != nil || p.FromMS >= p.UntilMS || snapshot.UnixMilli() < int64(p.UntilMS) || len(p.Items) > 100 ||
		(p.Cursor == "" && p.CoveredThroughMS != p.UntilMS) || (p.Cursor != "" && p.CoveredThroughMS != 0) {
		return false
	}
	if window, ok := request["window_ms"].(float64); ok && (window <= 0 || p.UntilMS-p.FromMS != uint64(window) || int64(p.UntilMS) != snapshot.UnixMilli()) {
		return false
	}
	seen := map[string]bool{}
	for _, run := range p.Items {
		if seen[run.RunID] || run.Workflow != p.Workflow || run.ReleaseSHA256 != p.ReleaseSHA256 || run.CreatedMS < p.FromMS || run.CreatedMS >= p.UntilMS {
			return false
		}
		seen[run.RunID] = true
	}
	return true
}
