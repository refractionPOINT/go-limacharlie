package limacharlie

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
)

// WorkflowAnswer is an answer that a Workflows call accepted, as the service
// sent it.
type WorkflowAnswer struct {
	// Operation is the operation of the contract, such as "get_replay", or
	// "workflows_fleet" for WorkflowFleetActivations, "workflows_fleet_attention",
	// "workflows_fleet_stops", "workflows_fleet_stop_changes",
	// "workflows_fleet_stop_status",
	// "workflows_fleet_held_actions" and "workflows_fleet_decide_held" for the
	// others.
	Operation string
	// Body is the JSON of the answer. In a page whose rows expire one by one
	// the expired rows are left out, as in the result of the call.
	// It can hold private values, such as signed upload URLs: do not log it.
	Body json.RawMessage
	// UnknownFields are the paths of the fields that the result of the call
	// does not have, because only a later version of this SDK knows them. "*"
	// stands for a map key or an index: "items/*/new_field". They are not
	// checked. Show them, but decide nothing by them.
	UnknownFields []string
}

// Format keeps the answer out of a log: it prints only the operation.
func (a WorkflowAnswer) Format(s fmt.State, _ rune) {
	fmt.Fprintf(s, "WorkflowAnswer(%s, redacted)", a.Operation)
}

type workflowAnswerKey struct{}

// WithWorkflowAnswers returns a context whose Workflows calls also give each
// answer to see, after it was checked and before the call returns. A result of
// this SDK has only the fields of its own version: use this to show or keep
// the fields that a later service added. see runs in the goroutine of the
// call. The answers to a write of a Hive record are not among them.
func WithWorkflowAnswers(ctx context.Context, see func(WorkflowAnswer)) context.Context {
	return context.WithValue(ctx, workflowAnswerKey{}, see)
}

func workflowAnswered(ctx context.Context, op string, body []byte, unknown []string) {
	if see, _ := ctx.Value(workflowAnswerKey{}).(func(WorkflowAnswer)); see != nil {
		for i, path := range unknown {
			unknown[i] = path[1:]
		}
		see(WorkflowAnswer{Operation: op, Body: slices.Clone(body), UnknownFields: unknown})
	}
}
