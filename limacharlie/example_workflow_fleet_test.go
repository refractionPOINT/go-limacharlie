package limacharlie_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/refractionPOINT/go-limacharlie/limacharlie"
)

// A staged promotion across an MSSP's tenants: plan (drift), dry run,
// canary, health gate, next wave, and an explicit rollback.
func ExampleWorkflowFleet() {
	ctx := context.Background()
	spec, err := os.ReadFile("rollouts/triage.yaml")
	if err != nil {
		fmt.Println(err)
		return
	}
	rollout, err := limacharlie.ParseWorkflowRollout(spec, func(p string) ([]byte, error) {
		return os.ReadFile(filepath.Join("rollouts", filepath.Clean("/"+p)))
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	// One Organization per declared org, each with its own credentials. The
	// fleet never contacts any other org.
	orgs := map[string]*limacharlie.Organization{}
	for _, st := range rollout.Stages {
		for _, oid := range st.Orgs {
			org, err := limacharlie.NewOrganizationFromClientOptions(limacharlie.ClientOptions{OID: oid}, nil)
			if err != nil {
				fmt.Println(err)
				return
			}
			orgs[oid] = org
		}
	}
	fleet, err := limacharlie.NewWorkflowFleet(*rollout, orgs)
	if err != nil {
		fmt.Println(err)
		return
	}

	// Drift: every org's source and policy digests against the rollout.
	for _, o := range fleet.Plan(ctx).Drift() {
		fmt.Println(o.OID, o.State, o.Issues)
	}

	// Dry run, then the canary.
	if _, err := fleet.Promote(ctx, "canary", limacharlie.WorkflowFleetOptions{Mode: limacharlie.WorkflowFleetDryRun}); err != nil {
		fmt.Println(err)
		return
	}
	res, err := fleet.Promote(ctx, "canary", limacharlie.WorkflowFleetOptions{Mode: limacharlie.WorkflowFleetExecute})
	if err != nil || !res.Complete() {
		fmt.Println("canary not complete:", err)
		return
	}

	// At least one health window later (a later run of the same tool): the
	// canary's health gate is checked by Promote before the next wave is
	// written. CheckHealth shows it without writing.
	if h, err := fleet.CheckHealth(ctx, "canary", limacharlie.WorkflowFleetOptions{}); err == nil {
		fmt.Println("canary healthy:", h.Passed, "as of", time.Now().Format(time.RFC3339))
	}
	res, err = fleet.Promote(ctx, "wave-1", limacharlie.WorkflowFleetOptions{Mode: limacharlie.WorkflowFleetExecute})
	if errors.Is(err, limacharlie.ErrWorkflowStageBlocked) && res != nil && res.Health != nil && !res.Health.Passed {
		// Roll the canary back: policies only, explicit orgs.
		oids, _ := fleet.StageOrgs("canary")
		if _, err := fleet.Rollback(ctx, oids, limacharlie.WorkflowFleetOptions{Mode: limacharlie.WorkflowFleetExecute}); err != nil {
			fmt.Println(err)
		}
	}
}

// Simulating a draft against detections you already read, before review.
func ExampleOrganization_WorkflowImpact() {
	ctx := context.Background()
	org, err := limacharlie.NewOrganizationFromClientOptions(limacharlie.ClientOptions{}, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	source := `{"schema":1,"inputs":{"sid":"string"},"steps":[{"id":"copy","use":"transform","with":{"sid":"$input.sid"}}]}`
	// Build the samples locally, e.g. from detections listed with your own
	// permissions. The service fetches nothing and echoes nothing back.
	samples := []map[string]any{{"sid": "sensor-1"}, {"sid": "sensor-2"}}
	imp, err := org.WorkflowImpact(ctx, limacharlie.WorkflowImpactRequest{Source: source, Samples: samples})
	if limacharlie.IsWorkflowOutcomeUnknown(err) {
		// Costly and never re-sent automatically: decide yourself.
		return
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, r := range imp.Results {
		fmt.Println(samples[r.SampleIndex()]["sid"], r.State, r.Reason)
	}
	// Ask for review of this exact digest. Approving the review never
	// approves the digest: a policy writer does that separately.
	_, err = org.WorkflowAddReview(ctx, limacharlie.WorkflowAddReviewRequest{
		WorkflowReviewRef: limacharlie.WorkflowReviewRef{Workflow: "triage", SHA256: imp.SHA256},
		Action:            limacharlie.WorkflowReviewRequest,
		Message:           "Impact: see counts in the ticket.",
	})
	if err != nil {
		fmt.Println(err)
	}
}
