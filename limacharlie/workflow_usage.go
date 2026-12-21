package limacharlie

import (
	"context"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

const (
	// The most sources one usage page holds when the request sets no limit.
	workflowUsageSources = 5000
	// 5 million source organizations: only a server that never ends its
	// pages gets there.
	workflowUsagePages = 1000
)

// workflowUsagePage checks one usage answer against its request: only a
// split by source has sources and a cursor, and the sources are ordered.
func workflowUsagePage(p *wf.Usage, request wf.Object) bool {
	if request["by"] == nil {
		return len(p.Sources) == 0 && p.Cursor == ""
	}
	most := workflowUsageSources
	if limit, ok := request["limit"].(float64); ok {
		most = int(limit)
	}
	if len(p.Sources) > most || p.Cursor != "" && len(p.Sources) == 0 {
		return false
	}
	for i := 1; i < len(p.Sources); i++ {
		if p.Sources[i-1].SourceOID >= p.Sources[i].SourceOID {
			return false
		}
	}
	return true
}

// WorkflowUsageBySource returns one UTC month's usage (period "YYYY-MM") of
// the organization, or of one workflow, with the runs and events of every
// source organization. It follows the cursor to the last page. All pages
// come from the same snapshot, so the totals and the sources always agree.
// An error returns no usage, never a partial list. Use
// WorkflowRunUsagePages to handle the sources one page at a time. Requires
// workflow_policy.get.
func (org *Organization) WorkflowUsageBySource(ctx context.Context, period, workflow string) (*wf.Usage, error) {
	var out *wf.Usage
	// Small pages: the service bounds the size of one response.
	in := wf.RunUsageRequest{Period: period, Workflow: workflow, By: "source", Limit: 100}
	err := org.WorkflowRunUsagePages(ctx, in, workflowUsagePages, func(page *wf.Usage) error {
		if out == nil {
			out = page
			return nil
		}
		if !workflowUsageFollows(out, page) {
			return &WorkflowError{Code: "invalid_response", Status: 200}
		}
		out.Sources = append(out.Sources, page.Sources...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	out.Cursor = ""
	return out, nil
}

// workflowUsageFollows reports whether next continues usage: the same month
// totals, and only sources after the ones already read.
func workflowUsageFollows(usage, next *wf.Usage) bool {
	if n := len(usage.Sources); n > 0 && len(next.Sources) > 0 && usage.Sources[n-1].SourceOID >= next.Sources[0].SourceOID {
		return false
	}
	return usage.RunCount == next.RunCount && usage.ProviderCalls == next.ProviderCalls &&
		usage.CPUMS == next.CPUMS && usage.MemoryMibMS == next.MemoryMibMS &&
		usage.StorageBytes == next.StorageBytes && usage.EgressBytes == next.EgressBytes &&
		usage.AITokens == next.AITokens && usage.CostMicros == next.CostMicros
}
