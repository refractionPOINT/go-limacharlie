package limacharlie

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

const (
	// WorkflowFleetMaxLimit is the most orgs one fleet page covers.
	WorkflowFleetMaxLimit = 2048
	// WorkflowFleetMaxOIDs is the most explicit orgs a fleet request names.
	WorkflowFleetMaxOIDs = 10000
)

// WorkflowFleetRequest selects the orgs and policies of a fleet status page.
// Every field is optional. Without OIDs or GroupID the page spans every org
// the caller can see; orgs where the caller lacks workflow_policy.get are
// left out.
type WorkflowFleetRequest struct {
	// Workflow keeps only this policy name.
	Workflow string `json:"workflow,omitempty"`
	// PackageSHA256 keeps only policies running this package.
	PackageSHA256 string `json:"package_sha256,omitempty"`
	// GroupID adds the members of this org group (the caller must belong to it).
	GroupID string `json:"group_id,omitempty"`
	// OIDs names explicit orgs (at most WorkflowFleetMaxOIDs).
	OIDs []string `json:"oids,omitempty"`
	// Cursor is the previous page's Cursor, an opaque token bound to the
	// other fields (send them unchanged).
	Cursor string `json:"cursor,omitempty"`
	// Limit is the number of orgs per page (1 to WorkflowFleetMaxLimit; 0 for
	// the service default).
	Limit int `json:"limit,omitempty"`
}

// WorkflowFleetActivation is one org's policy status. State "unknown" with
// Reason "SITE_UNAVAILABLE" means the org's region did not answer: the org is
// listed, its status is not known.
type WorkflowFleetActivation struct {
	OID           string `json:"oid"`
	Name          string `json:"name,omitempty"`
	Workflow      string `json:"workflow,omitempty"`
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
	ReleaseSHA256 string `json:"release_sha256,omitempty"`
	PackageSHA256 string `json:"package_sha256,omitempty"`
	Author        string `json:"author,omitempty"`
	Revision      string `json:"revision,omitempty"`
	SelectedMS    uint64 `json:"selected_ms,omitempty"`
}

// WorkflowFleetPage is one page of fleet status, sorted by org then workflow.
// A page may end inside an org's policies, so the next page can start with
// more of the same org. A page may hold no items and still carry a Cursor:
// only a page without one is the last.
//
// When the rest of an org a page ended inside cannot be read now, the page
// holds only that org, as "unknown", and repeats the request's Cursor (see
// Repeats): send the same request again later.
type WorkflowFleetPage struct {
	Items  []WorkflowFleetActivation `json:"items"`
	Cursor string                    `json:"cursor,omitempty"`
}

// Repeats reports whether the page answers a request for cursor without
// moving on: the next request must wait and repeat the same cursor.
func (p WorkflowFleetPage) Repeats(cursor string) bool { return cursor != "" && p.Cursor == cursor }

// workflowFleetRetryWaits is how long WorkflowFleetActivationsPages waits
// before each new try of a page that repeated its cursor.
var workflowFleetRetryWaits = []time.Duration{time.Second, 2 * time.Second}

// workflowFleetCursorRe is an opaque fleet cursor: unpadded base64url of at
// most 4096 bytes.
var workflowFleetCursorRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func validFleetCursor(s string) bool { return len(s) <= 4096 && workflowFleetCursorRe.MatchString(s) }

var workflowFleetStates = []string{"ready", "awaiting_review", "paused", "disabled", "denied", "revoked", "blocked", "unknown"}

func (in WorkflowFleetRequest) valid() bool {
	if in.Workflow != "" && !ValidWorkflowName(in.Workflow) || in.PackageSHA256 != "" && !workflowSHA256Re.MatchString(in.PackageSHA256) ||
		in.GroupID != "" && !workflowOIDRe.MatchString(in.GroupID) || in.Cursor != "" && !validFleetCursor(in.Cursor) ||
		in.Limit < 0 || in.Limit > WorkflowFleetMaxLimit || len(in.OIDs) > WorkflowFleetMaxOIDs {
		return false
	}
	seen := make(map[string]bool, len(in.OIDs))
	for _, oid := range in.OIDs {
		if !ValidWorkflowOID(oid) || seen[oid] {
			return false
		}
		seen[oid] = true
	}
	return true
}

// WorkflowFleetActivations sends POST /workflows-fleet/activations once:
// the activation status of Workflows policies across the caller's orgs.
// Requires workflow_policy.get in each org listed. The organization only
// supplies the credentials; the page spans every selected org.
func (org *Organization) WorkflowFleetActivations(ctx context.Context, in WorkflowFleetRequest) (*WorkflowFleetPage, error) {
	if !in.valid() {
		return nil, ErrWorkflowRequest
	}
	body, err := json.Marshal(in)
	if err != nil {
		return nil, ErrWorkflowRequest
	}
	raw, err := org.workflowHTTP(ctx, "workflows_fleet", "POST", "workflows-fleet/activations", body, nil, 8<<20, false, 200)
	if err != nil {
		return nil, err
	}
	var page WorkflowFleetPage
	if workflowStrictDecode(raw, &page) != nil || page.Items == nil || !page.valid(in) {
		return nil, &WorkflowError{Code: "invalid_response", Status: 200}
	}
	return &page, nil
}

// valid binds a page to its request: sorted unique items of valid orgs in
// the requested orgs, workflow and package, and a cursor that moves unless
// the page is only the unknown org to retry.
func (p WorkflowFleetPage) valid(in WorkflowFleetRequest) bool {
	requested := map[string]bool{}
	for _, oid := range in.OIDs {
		requested[oid] = true
	}
	if p.Cursor != "" && !validFleetCursor(p.Cursor) || p.Repeats(in.Cursor) && (len(p.Items) != 1 || p.Items[0].State != "unknown") {
		return false
	}
	for i, item := range p.Items {
		if !ValidWorkflowOID(item.OID) || !slices.Contains(workflowFleetStates, item.State) || item.Workflow != "" && !ValidWorkflowName(item.Workflow) ||
			len(in.OIDs) > 0 && in.GroupID == "" && !requested[item.OID] {
			return false
		}
		if i > 0 {
			prev := p.Items[i-1]
			if prev.OID > item.OID || prev.OID == item.OID && prev.Workflow >= item.Workflow {
				return false
			}
		}
		if item.State == "unknown" {
			if item.Workflow != in.Workflow || item.PackageSHA256 != "" || item.ReleaseSHA256 != "" {
				return false
			}
			continue
		}
		if item.Workflow == "" || in.Workflow != "" && item.Workflow != in.Workflow || in.PackageSHA256 != "" && item.PackageSHA256 != in.PackageSHA256 ||
			item.PackageSHA256 != "" && !workflowSHA256Re.MatchString(item.PackageSHA256) || item.ReleaseSHA256 != "" && !workflowSHA256Re.MatchString(item.ReleaseSHA256) ||
			item.Reason != "" && !workflowCodeRe.MatchString(item.Reason) {
			return false
		}
	}
	return true
}

// WorkflowFleetActivationsPages follows the cursor until the last page or
// until maxPages pages were read (ErrWorkflowIncomplete). A page that repeats
// its cursor is asked for again after a short wait, up to three times in all.
// If the org's region still does not answer, visit gets that page and the
// call returns a retryable WorkflowError (code "unavailable", reason
// "SITE_UNAVAILABLE"): resume later with the page's Cursor.
func (org *Organization) WorkflowFleetActivationsPages(ctx context.Context, in WorkflowFleetRequest, maxPages int, visit func(*WorkflowFleetPage) error) error {
	if visit == nil {
		return ErrWorkflowRequest
	}
	return workflowPages(maxPages, in.Cursor, func(cursor string) (string, error) {
		in.Cursor = cursor
		page, err := org.WorkflowFleetActivations(ctx, in)
		for _, wait := range workflowFleetRetryWaits {
			if err != nil || !page.Repeats(cursor) {
				break
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(wait):
			}
			page, err = org.WorkflowFleetActivations(ctx, in)
		}
		if err != nil {
			return "", err
		}
		if err := visit(page); err != nil {
			return "", err
		}
		if page.Repeats(cursor) {
			return "", &WorkflowError{Code: "unavailable", Reason: "SITE_UNAVAILABLE", Status: 200, Retryable: true}
		}
		return page.Cursor, nil
	})
}

// WorkflowListReviewQueuePages lists the releases awaiting review, newest
// frozen first, optionally for one workflow: list_releases with state
// awaiting_review. Requires workflow.get and workflow_policy.get.
func (org *Organization) WorkflowListReviewQueuePages(ctx context.Context, workflow string, maxPages int, visit func(*wf.ReleasePage) error) error {
	return org.WorkflowListReleasesPages(ctx, wf.ListReleasesRequest{State: "awaiting_review", Workflow: workflow}, maxPages, visit)
}
