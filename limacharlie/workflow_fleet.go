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
// left out, and the first page says how many (WorkflowFleetReach).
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
	// Health adds LastRunMS, LastState, OpenAlerts and ConnectionProblems to
	// each item. They need workflow.run.get in the org too. A client with
	// ClientOptions.UID whose Permissions lack it is refused.
	Health bool `json:"health,omitempty"`
	// Tag keeps only workflows whose record has this tag. It looks at all of
	// them, also those that an item leaves out.
	Tag string `json:"tag,omitempty"`
}

// WorkflowFleetActivation is one org's policy status. State "unknown" with
// Reason "SITE_UNAVAILABLE" means the org's region gave no usable answer: the org is
// listed, its status is not known. With the other reasons asking again does
// not help: "NOT_OPEN" means that Workflows is not open in its region,
// "NOT_SUPPORTED" that its region cannot answer this yet (the org may have
// workflows, and nobody read them), and "ORG_NOT_IN_REGION" that the region
// does not have the org.
type WorkflowFleetActivation struct {
	OID           string `json:"oid"`
	Name          string `json:"name,omitempty"`
	Workflow      string `json:"workflow,omitempty"`
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
	ReleaseSHA256 string `json:"release_sha256,omitempty"`
	PackageSHA256 string `json:"package_sha256,omitempty"`
	Author        string `json:"author,omitempty"`
	// AuthorLabel is a readable name of Author, for display only.
	AuthorLabel string `json:"author_label,omitempty"`
	Revision    string `json:"revision,omitempty"`
	SelectedMS  uint64 `json:"selected_ms,omitempty"`
	// Profile and ProfileSHA256 are those of the live policy.
	Profile       string `json:"profile,omitempty"`
	ProfileSHA256 string `json:"profile_sha256,omitempty"`
	// PolicySHA256 is a digest of the live policy for comparing orgs: equal
	// digests mean the same grants and limits, whatever each org sets for
	// itself (owner, monitor, pause, hourly limits, queue, source orgs, kept
	// releases). A difference never means that a write is needed. It is not
	// the intent digest of a release, and nothing accepts it as an input.
	PolicySHA256 string `json:"policy_sha256,omitempty"`
	// BlockingChild is the pinned child workflow that keeps this one from
	// running, when that is known. With Remedy "save_policy" somebody changed it.
	BlockingChild string `json:"blocking_child,omitempty"`
	// RebuildRequired says that the region no longer supports the version that
	// the active release was built for, or, with RebuildByMS, supports it only
	// until that time. Nil when that is not known.
	RebuildRequired *bool  `json:"rebuild_required,omitempty"`
	RebuildByMS     uint64 `json:"rebuild_by_ms,omitempty"`
	// Lift is what brings a blocked release back: "approve" (somebody
	// with workflow.approve approves it), "save" (write the policy again) or "release" (only a new
	// release helps). With BlockingChild it is about that child, except with
	// Remedy "save_policy". Empty when nothing blocks, or when a revocation must
	// be cleared first.
	Lift string `json:"lift,omitempty"`
	// StaleReference is the record that changed since a release that is
	// blocked with STALE_REFERENCES was prepared.
	StaleReference *wf.StaleReference `json:"stale_reference,omitempty"`
	// DisabledBecause is turned_off or expired, and ExpiredAtMS when a policy
	// expired.
	DisabledBecause string `json:"disabled_because,omitempty"`
	ExpiredAtMS     uint64 `json:"expired_at_ms,omitempty"`
	// VersionBecause says why the saved version of the workflow cannot be used,
	// with the Reason CANDIDATE_NOT_FOUND: turned_off, or expired at
	// VersionExpiredAtMS. Empty when the version is not there or the caller may
	// not see it.
	VersionBecause     string `json:"version_because,omitempty"`
	VersionExpiredAtMS uint64 `json:"version_expired_at_ms,omitempty"`
	// LiveSinceMS is since when new starts use ReleaseSHA256, or 0 when they do
	// not or when the service cannot tell.
	LiveSinceMS uint64 `json:"live_since_ms,omitempty"`
	// ExpiresAtMS is when the policy will expire. Nothing starts from then on.
	ExpiresAtMS uint64 `json:"expires_at_ms,omitempty"`
	// Stop says that somebody stopped the workflow. State is then revoked, and
	// only WorkflowFleetLift with its StopID brings the workflow back.
	Stop *wf.Stop `json:"stop,omitempty"`
	// WaitingSinceMS is since when an update waits for its review. Standing is
	// the release that new starts use until then, or after a denial of the
	// update: State, ReleaseSHA256 and PackageSHA256 are those of the update.
	// Nil when nothing runs until the approval.
	WaitingSinceMS uint64              `json:"waiting_since_ms,omitempty"`
	Standing       *wf.StandingRelease `json:"standing,omitempty"`
	// Renewed is there while a release that nobody saved waits for its first
	// review. It names at most 8 of the records whose change made the service
	// prepare it, and counts the others in More.
	Renewed *wf.Renewed `json:"renewed,omitempty"`
	// LastRunMS is when the last run was created, LastState its state, LastReason
	// why it ended so, LastFailedAt the step where it failed, and OpenAlerts how many alerts of
	// the workflow are open. They come with
	// Health. Without the permission the item has HealthWithheld instead.
	LastRunMS      uint64       `json:"last_run_ms,omitempty"`
	LastState      string       `json:"last_state,omitempty"`
	LastReason     string       `json:"last_reason,omitempty"`
	LastFailedAt   *wf.FailedAt `json:"last_failed_at,omitempty"`
	OpenAlerts     *uint64      `json:"open_alerts,omitempty"`
	HealthWithheld bool         `json:"health_withheld,omitempty"`
	// StartsLastDay and FailuresLastDay count from DayCountedSinceMS on: this
	// clock hour (UTC) and the 23 before it. They come with Health, and are nil
	// when nobody counted, which is not 0. With LastDayAtLeast there may be more
	// of both, also of a 0: WorkflowGetHealth has the exact numbers.
	DayCountedSinceMS uint64  `json:"day_counted_since_ms,omitempty"`
	StartsLastDay     *uint64 `json:"starts_last_day,omitempty"`
	FailuresLastDay   *uint64 `json:"failures_last_day,omitempty"`
	LastDayAtLeast    bool    `json:"last_day_at_least,omitempty"`
	// ConnectionProblems says how many connections of the release that runs
	// cannot sign in, and the first of their codes. It comes with Health, and is
	// nil when there is none. State stays as it is. Show a code that you do not
	// know as it is.
	ConnectionProblems *wf.ConnectionProblems `json:"connection_problems,omitempty"`
	// Description and Tags are those of the workflow record. There are at most 16
	// Tags, and TagsMore says that the record has others. People wrote them:
	// escape them before you print them to a terminal.
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	TagsMore    bool     `json:"tags_more,omitempty"`
}

// WorkflowFleetReach says which orgs a list is about. It comes with the first
// page only, so keep it when you follow the Cursor. An empty list is no
// all-clear for the orgs that nobody asked.
type WorkflowFleetReach struct {
	// Asked is how many orgs of the selection the list is about: those where
	// the caller holds the permission that the list needs, also when their
	// region did not answer. With 0 nothing was asked. Nil on a first page
	// means that the service is older and cannot tell.
	Asked *uint64 `json:"asked,omitempty"`
	// NotAllowed are orgs of the selection where the caller lacks the
	// permission, by ID and at most 1000. Members of the group that the caller
	// cannot access at all are not mentioned.
	NotAllowed []string `json:"not_allowed,omitempty"`
	// NotAllowedCount is how many there are, also those that NotAllowed does
	// not name.
	NotAllowedCount uint64 `json:"not_allowed_count,omitempty"`
}

// accept checks the fields against the answer as it came, all of them or none,
// and against the request: asked are the orgs that it names, and oids those that
// the rows of the page are about. An older service has only the NotAllowed of
// WorkflowFleetStopChanges, with all orgs, so the number is set from it.
func (r *WorkflowFleetReach) accept(answer wf.Object, groupID string, asked, oids []string) bool {
	if !workflowFleetOrgs(groupID, asked, oids...) || !workflowFleetOrgs(groupID, asked, r.NotAllowed...) {
		return false
	}
	seen := make(map[string]bool, len(r.NotAllowed))
	for _, oid := range r.NotAllowed {
		if seen[oid] {
			return false
		}
		seen[oid] = true
	}
	if slices.ContainsFunc(oids, func(oid string) bool { return seen[oid] }) {
		return false
	}
	_, hasAsked := answer["asked"]
	_, hasCount := answer["not_allowed_count"]
	if !hasAsked && !hasCount {
		r.NotAllowedCount = uint64(len(r.NotAllowed))
		return true
	}
	if !workflowFleetHas(answer, "asked", "not_allowed", "not_allowed_count") ||
		uint64(len(r.NotAllowed)) > r.NotAllowedCount || len(r.NotAllowed) == 0 && r.NotAllowedCount > 0 {
		return false
	}
	// An org that was named is asked or refused, whether it exists or not, and so
	// is each that has a row.
	for _, oid := range slices.Concat(asked, oids) {
		seen[oid] = true
	}
	rows := make(map[string]bool, len(oids))
	for _, oid := range oids {
		rows[oid] = true
	}
	count := *r.Asked + r.NotAllowedCount
	return count >= uint64(len(seen)) && *r.Asked >= uint64(len(rows)) && (len(asked) == 0 || groupID != "" || count == uint64(len(asked)))
}

// workflowFleetReachOnce reports whether an answer has all fields of
// WorkflowFleetReach on the first page and none on a later one, for the lists
// whose service always says it so.
func workflowFleetReachOnce(answer wf.Object, first bool) bool {
	return !slices.ContainsFunc([]string{"asked", "not_allowed", "not_allowed_count"}, func(name string) bool {
		_, there := answer[name]
		return there != first
	})
}

// WorkflowFleetPage is one page of fleet status, sorted by org then workflow.
// A page may end inside an org's policies, so the next page can start with
// more of the same org. A page may hold no items and still carry a Cursor:
// only a page without one is the last.
//
// When the region of an org a page ended inside does not answer, the next page
// holds only that org, as "unknown", and its Cursor asks for the rest of that
// org again. WorkflowFleetActivationsPages handles that.
type WorkflowFleetPage struct {
	// WorkflowFleetReach is about workflow_policy.get.
	WorkflowFleetReach
	Items  []WorkflowFleetActivation `json:"items"`
	Cursor string                    `json:"cursor,omitempty"`
}

// retries returns the org whose policies the page's cursor asks for again, or
// "". The page then holds only that org, as unknown. With a workflow filter an
// org has one item, so a page never ends inside one. A page that lists one
// unreachable org and moves on looks the same: following its cursor tells
// them apart.
func (p WorkflowFleetPage) retries(in WorkflowFleetRequest) string {
	if in.Workflow != "" || in.Cursor == "" || p.Cursor == "" || len(p.Items) != 1 ||
		p.Items[0].State != "unknown" || p.Items[0].Reason != "SITE_UNAVAILABLE" {
		return ""
	}
	return p.Items[0].OID
}

// workflowFleetRetryWaits is how long WorkflowFleetActivationsPages waits
// before each new try of an org that did not answer. The service moves on
// after its third retry. When that page lists only the org, it looks like
// another retry, and one more request, without a wait, tells them apart.
var workflowFleetRetryWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 0}

// workflowFleetCursorRe is an opaque fleet cursor: unpadded base64url of at
// most 4096 bytes.
var workflowFleetCursorRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func validFleetCursor(s string) bool { return len(s) <= 4096 && workflowFleetCursorRe.MatchString(s) }

func (in WorkflowFleetRequest) valid() bool {
	if in.Workflow != "" && !ValidWorkflowName(in.Workflow) || in.PackageSHA256 != "" && !workflowSHA256Re.MatchString(in.PackageSHA256) ||
		in.GroupID != "" && !workflowOIDRe.MatchString(in.GroupID) || in.Cursor != "" && !validFleetCursor(in.Cursor) ||
		in.Limit < 0 || in.Limit > WorkflowFleetMaxLimit || len(in.OIDs) > WorkflowFleetMaxOIDs {
		return false
	}
	if tag, err := json.Marshal(in.Tag); in.Tag != "" && (err != nil || wf.Validate("find_text", tag) != nil) {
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
// supplies the credentials: with a user API key (ClientOptions.UID) the page
// spans every org of that user, and with an organization API key or a JWT only
// the orgs the key or JWT names.
func (org *Organization) WorkflowFleetActivations(ctx context.Context, in WorkflowFleetRequest) (*WorkflowFleetPage, error) {
	if !in.valid() {
		return nil, ErrWorkflowRequest
	}
	if in.Health && org != nil && org.client != nil {
		if err := org.workflowFleetLimit("workflow.run.get"); err != nil {
			return nil, err
		}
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
	unknown, err := workflowReplyDecodeUnknown(raw, &page)
	parsed, _ := wf.Parse(raw)
	answer, _ := parsed.(wf.Object)
	if err != nil || page.Items == nil || !page.valid(in) || !page.accept(answer, in.GroupID, in.OIDs, page.oids()) {
		return nil, &WorkflowError{Code: "invalid_response", Status: 200}
	}
	workflowAnswered(ctx, "workflows_fleet", raw, unknown)
	return &page, nil
}

func (p WorkflowFleetPage) oids() []string {
	oids := make([]string, len(p.Items))
	for i, item := range p.Items {
		oids[i] = item.OID
	}
	return slices.Compact(oids)
}

// valid binds a page to its request: sorted unique items of valid orgs in
// the requested orgs, workflow and package, and a cursor that moves.
func (p WorkflowFleetPage) valid(in WorkflowFleetRequest) bool {
	requested := map[string]bool{}
	for _, oid := range in.OIDs {
		requested[oid] = true
	}
	if p.Cursor != "" && !validFleetCursor(p.Cursor) || p.Cursor != "" && p.Cursor == in.Cursor {
		return false
	}
	for i, item := range p.Items {
		if !ValidWorkflowOID(item.OID) || !workflowCodeRe.MatchString(item.State) || item.Workflow != "" && !ValidWorkflowName(item.Workflow) ||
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
			if item.Workflow != in.Workflow || item.PackageSHA256 != "" || item.ReleaseSHA256 != "" ||
				item.Profile != "" || item.ProfileSHA256 != "" || item.PolicySHA256 != "" || item.BlockingChild != "" ||
				item.AuthorLabel != "" || item.RebuildRequired != nil || item.RebuildByMS != 0 ||
				item.StaleReference != nil || item.DisabledBecause != "" || item.Stop != nil || item.WaitingSinceMS != 0 || item.Standing != nil || item.ExpiresAtMS != 0 || item.LastRunMS != 0 || item.LastFailedAt != nil || item.OpenAlerts != nil || item.ConnectionProblems != nil || item.Renewed != nil ||
				item.VersionBecause != "" || item.VersionExpiredAtMS != 0 || item.LiveSinceMS != 0 || item.DayCountedSinceMS != 0 || item.StartsLastDay != nil || item.FailuresLastDay != nil || item.LastDayAtLeast ||
				item.Description != "" || len(item.Tags) != 0 || item.TagsMore {
				return false
			}
			continue
		}
		if item.Workflow == "" || in.Workflow != "" && item.Workflow != in.Workflow || in.PackageSHA256 != "" && item.PackageSHA256 != in.PackageSHA256 ||
			item.PackageSHA256 != "" && !workflowSHA256Re.MatchString(item.PackageSHA256) || item.ReleaseSHA256 != "" && !workflowSHA256Re.MatchString(item.ReleaseSHA256) ||
			item.Reason != "" && !workflowCodeRe.MatchString(item.Reason) || item.Profile != "" && !ValidWorkflowName(item.Profile) ||
			item.ProfileSHA256 != "" && !workflowSHA256Re.MatchString(item.ProfileSHA256) || item.PolicySHA256 != "" && !workflowSHA256Re.MatchString(item.PolicySHA256) ||
			item.BlockingChild != "" && !ValidWorkflowName(item.BlockingChild) || !validPersonLabel(item.AuthorLabel) ||
			item.DisabledBecause != "" && !workflowCodeRe.MatchString(item.DisabledBecause) || item.LastState != "" && !workflowCodeRe.MatchString(item.LastState) ||
			item.VersionBecause != "" && !workflowCodeRe.MatchString(item.VersionBecause) ||
			item.LastReason != "" && !workflowCodeRe.MatchString(item.LastReason) || item.LastFailedAt != nil && !workflowFleetModel(item.LastFailedAt, "FailedAt") ||
			item.StaleReference != nil && !workflowFleetModel(item.StaleReference, "StaleReference") || item.Stop != nil && !workflowFleetModel(item.Stop, "Stop") ||
			item.Standing != nil && !workflowFleetModel(item.Standing, "StandingRelease") || item.Renewed != nil && !workflowFleetModel(item.Renewed, "Renewed") ||
			item.ConnectionProblems != nil && !workflowFleetModel(item.ConnectionProblems, "ConnectionProblems") ||
			!workflowFleetModel(wf.FleetActivation{
				OID: item.OID, Workflow: item.Workflow, State: "ready", Description: item.Description, Tags: item.Tags, TagsMore: item.TagsMore,
			}, "FleetActivation") || slices.Contains(item.Tags, "") {
			return false
		}
	}
	return true
}

// validPersonLabel holds the readable name of a person, which people are shown, to the contract. It may be absent.
func validPersonLabel(label string) bool {
	raw, err := json.Marshal(label)
	return label == "" || err == nil && wf.Validate("person_label", raw) == nil
}

// WorkflowFleetActivationsPages follows the cursor until the last page. visit
// gets at most maxPages pages; when more remain, the call returns
// ErrWorkflowIncomplete and the last visited page's Cursor resumes the walk.
//
// When the region of an org a page ended inside does not answer, the rest of
// that org is asked for again, after waits of 1, 2 and 4 seconds. If it
// answers, visit never sees the org as unknown for this. If it does not, the
// service moves on to the other orgs. The org is then asked for once more from
// where it stopped, and visit sees it as unknown unless that request shows
// that it answered. When maxPages, a failed request or the end of ctx stops the
// walk before that, visit gets a last page with the org as unknown, and its
// Cursor resumes the walk from there. If the service does not move on, visit
// gets a last page with that org as unknown, and the call returns a retryable
// WorkflowError (code "unavailable", reason "SITE_UNAVAILABLE"): resume later
// with that page's Cursor. An org can be listed as unknown more than once.
//
// An error from visit ends the walk and is returned as it is, also from a last
// page. So visit must be able to run after ctx has ended.
//
// Each unreachable org can cost a wait and extra requests. For a walk of many
// orgs leave in.Limit at its default: a small limit spreads the unreachable
// orgs over many pages, which is slow and uses up the API's request quota.
func (org *Organization) WorkflowFleetActivationsPages(ctx context.Context, in WorkflowFleetRequest, maxPages int, visit func(*WorkflowFleetPage) error) error {
	if visit == nil || maxPages < 1 || maxPages > 10000 {
		return ErrWorkflowRequest
	}
	pages := 0 // the pages of the walk, without those that are asked for again
	show := func(page *WorkflowFleetPage) error {
		if pages == maxPages {
			return ErrWorkflowIncomplete
		}
		pages++
		return visit(page)
	}
	// held is an unknown org that visit has not seen, with the cursor that
	// asks for the rest of it from the start.
	var held *WorkflowFleetPage
	tries := 0
	// stop ends the walk with err before a held org is confirmed. The org's
	// cursor becomes the position that the walk reached, so that resuming
	// makes progress.
	stop := func(err error) error {
		if held != nil {
			held.Cursor = in.Cursor
			if err := visit(held); err != nil {
				return err
			}
		}
		return err
	}
	// A page of the walk takes a few requests at most. More means that the
	// service never moves on.
	for steps := 0; pages < maxPages && steps < 10*(maxPages+1); steps++ {
		page, err := org.WorkflowFleetActivations(ctx, in)
		if err != nil {
			return stop(err)
		}
		if held != nil && len(page.Items) == 0 && page.Cursor != "" {
			// The rest of the held org may still follow. The service counts
			// its retries anew from here.
			pages++
			tries = 0
			in.Cursor = page.Cursor
			continue
		}
		if held != nil && (len(page.Items) == 0 || page.Items[0].OID != held.Items[0].OID) {
			// The walk moved past the held org. Either it has nothing more, or
			// it still did not answer: only asking again tells.
			again := in
			again.Cursor = held.Cursor
			answer, err := org.WorkflowFleetActivations(ctx, again)
			if err != nil {
				return stop(err)
			}
			switch oid := answer.retries(again); {
			case oid == "":
				// The answer covers everything after the held org's cursor, so
				// it replaces the page. It may lead to a cursor used before.
				page = answer
			case oid <= held.Items[0].OID:
				// The org itself, or one before it when the cursor points
				// there: nothing says that the held org has answered.
				held.Cursor = in.Cursor
				if err := show(held); err != nil {
					return err
				}
				if pages == maxPages {
					return ErrWorkflowIncomplete
				}
			}
			held = nil
		}
		if oid := page.retries(in); oid != "" {
			if held == nil {
				held, tries = &WorkflowFleetPage{Items: page.Items, Cursor: in.Cursor}, 0
			}
			if tries == len(workflowFleetRetryWaits) {
				if err := show(held); err != nil {
					return err
				}
				return &WorkflowError{Code: "unavailable", Reason: "SITE_UNAVAILABLE", Status: 200, Retryable: true}
			}
			in.Cursor = page.Cursor
			if err := waitForRetry(ctx, workflowFleetRetryWaits[tries]); err != nil {
				return stop(err)
			}
			tries++
			continue
		}
		held = nil // it answered, or this page says it did not
		if err := show(page); err != nil {
			return err
		}
		if page.Cursor == "" {
			return nil
		}
		in.Cursor = page.Cursor
	}
	return stop(ErrWorkflowIncomplete)
}

// WorkflowListReviewQueuePages lists the releases awaiting review, newest
// frozen first, optionally for one workflow: list_releases with state
// awaiting_review. Requires workflow.get and workflow_policy.get.
func (org *Organization) WorkflowListReviewQueuePages(ctx context.Context, workflow string, maxPages int, visit func(*wf.ReleasePage) error) error {
	return org.WorkflowListReleasesPages(ctx, wf.ListReleasesRequest{State: "awaiting_review", Workflow: workflow}, maxPages, visit)
}
