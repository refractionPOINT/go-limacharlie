package workflow

import (
	"strings"
	"testing"
)

func TestProviderActions(t *testing.T) {
	ops := DefaultCatalog().Operations
	for _, tc := range []struct{ operation, adapter, kind, input, output string }{
		{"quota.sensor_plan@1", "lc", "read", "QuotaPlanInput", "QuotaPlanResult"},
		{"quota.sensor_raise@1", "lc", "effect", "QuotaRaiseInput", "QuotaRaiseResult"},
		{"mail.message@1", "lc", "read", "MailInput", "MailMessage"},
		{"mail.action@1", "lc", "read", "MailActionInput", "MailObservation"},
		{"mail.quarantine@1", "lc", "effect", "MailQuarantineInput", "MailDispatch"},
		{"okta.user@1", "okta", "read", "OktaUserInput", "OktaUser"},
		{"okta.suspend@1", "okta", "effect", "OktaSuspendInput", "OktaDispatch"},
		{"jira.inspect@1", "jira", "read", "TicketLink", "TicketPlan"},
		{"jira.sync@1", "jira", "effect", "TicketSync", "TicketReceipt"},
	} {
		want := AdapterOperation{Adapter: tc.adapter, Version: "1", Kind: tc.kind, Inputs: tc.input, Outputs: tc.output, Approval: tc.kind == "effect", Receipt: "none"}
		if got := ops[tc.operation]; got != want {
			t.Errorf("%s descriptor = %+v, want %+v", tc.operation, got, want)
		}
	}
}

func checkProviderInput[T comparable](t *testing.T, value T, invalid string) {
	t.Helper()
	raw, err := Canonical(value)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decode[T](raw); err != nil || got != value {
		t.Fatalf("decode %T = %+v, %v", value, got, err)
	}
	if _, err := Decode[T]([]byte(invalid)); err == nil {
		t.Fatalf("accepted invalid %T", value)
	}
}

func TestProviderInputs(t *testing.T) {
	const id = "bad82409-8f86-457e-a892-fea660a34fa0"
	checkProviderInput(t, QuotaPlanInput{Increment: 10, Headroom: 5, Ceiling: 200, CooldownSeconds: 3600},
		`{"increment":10,"headroom":5,"ceiling":200,"cooldown_seconds":-1}`)
	checkProviderInput(t, MailInput{MsgUuid: id}, `{"msg_uuid":"bad82409-8f86-457e-a892-fea660a34fa0","mailbox_id":"extra"}`)
	checkProviderInput(t, OktaUserInput{UserID: "00u12345678901234567"}, `{"user_id":"example@example.invalid"}`)
	checkProviderInput(t, TicketLink{CaseNumber: 1, CaseID: id, ProjectID: "12", IssueID: "34", Origin: "jira", Field: "comment", SourceID: "56"},
		`{"case_number":1,"case_id":"bad82409-8f86-457e-a892-fea660a34fa0","project_id":"12","issue_id":"34","origin":"jira","field":"description"}`)
}

func TestEntityRead(t *testing.T) {
	op := DefaultCatalog().Operations["entity.resolve@1"]
	if op != (AdapterOperation{Adapter: "lc", Version: "1", Kind: "read", Inputs: "EntityInput", Outputs: "EntityResult", Receipt: "none"}) {
		t.Fatal("unexpected identity lookup descriptor")
	}
	v := EntityResult{Input: EntityInput{Type: "hostname", Value: strings.Repeat("é", 512)}, IndexReady: true, PossibleCount: 1, Confidence: "none", ObservedAtMS: 1700000000000}
	b, err := Canonical(v)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decode[EntityResult](b); err != nil || got != v {
		t.Fatal("weak match round trip", err)
	}
	for _, mutate := range []func(*EntityResult){
		func(r *EntityResult) { r.Input.Value += "x" },
		func(r *EntityResult) { r.Input.Type = "ip" },
		func(r *EntityResult) { r.PossibleCount = 17 },
		func(r *EntityResult) { r.EntityID = "eu_wrong" },
		func(r *EntityResult) { r.Confidence = "possible" },
	} {
		bad := v
		mutate(&bad)
		raw, err := Canonical(bad)
		if err != nil || Validate("EntityResult", raw) == nil {
			t.Fatal("expected malformed resolver evidence to fail validation")
		}
	}
}
