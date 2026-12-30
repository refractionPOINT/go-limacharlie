package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// plainOperation is an operation without what it says for a reader and what it can refuse.
func plainOperation(t *testing.T, name string) AdapterOperation {
	t.Helper()
	op := DefaultCatalog().Operations[name]
	if op.Description == "" {
		t.Errorf("%s has no description", name)
	}
	op.Description, op.Permissions, op.Refusals, op.ApprovalArgs = "", nil, nil, nil
	return op
}

func TestProviderActions(t *testing.T) {
	for _, tc := range []struct{ operation, adapter, kind, input, output, extension string }{
		{"quota.sensor_plan@1", "lc", "read", "QuotaPlanInput", "QuotaPlanResult", ""},
		{"quota.sensor_raise@1", "lc", "effect", "QuotaRaiseInput", "QuotaRaiseResult", ""},
		{"mail.message@2", "lc", "read", "MailInput", "MailRecord", ""},
		{"adapter.get@1", "lc", "read", "AdapterInput", "AdapterView", ""},
		{"cases.merge@2", "cases", "effect", "CaseMergeInput2", "CaseMergeResult", ""},
		{"mail.quarantine_copies@2", "lc", "effect", "MailCopiesQuarantineInput", "MailCopiesDispatch", ""},
		{"mail.action@1", "lc", "read", "MailActionInput", "MailObservation", ""},
		{"mail.quarantine@2", "lc", "effect", "MailQuarantineInput", "MailDispatch", ""},
		{"okta.user@1", "okta", "read", "OktaUserInput", "OktaUser", ""},
		{"okta.suspend@1", "okta", "effect", "OktaSuspendInput", "OktaDispatch", ""},
		{"jira.inspect@1", "jira", "read", "TicketLink", "TicketPlan", ""},
		{"jira.sync@1", "jira", "effect", "TicketSync", "TicketReceipt", "ext-cases/add_case_note"},
		{"search.query@2", "lc", "read", "SearchInput2", "SearchResult2", ""},
	} {
		want := AdapterOperation{Adapter: tc.adapter, Version: "1", Kind: tc.kind, Inputs: tc.input, Outputs: tc.output, Approval: tc.kind == "effect", Receipt: "none", Extension: tc.extension}
		if got := plainOperation(t, tc.operation); !reflect.DeepEqual(got, want) {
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
	checkProviderInput(t, SearchInput2{Query: "q", StartMS: 1, EndMS: 2, Limit: 100, Cursor: "c"}, `{"query":"q","start_ms":1,"end_ms":2,"limit":101}`)
}

func TestFormAndSearchPages(t *testing.T) {
	form := `{"form":{"tag":["a","b"],"to":"+15550100"},"method":"POST","path":"/messages"}`
	in, err := Decode[HttpSendInput]([]byte(form))
	if err != nil || string(in.Form["to"]) != `"+15550100"` || string(in.Form["tag"]) != `["a","b"]` {
		t.Fatalf("form = %+v, %v", in, err)
	}
	if raw, err := Canonical(in); err != nil || string(raw) != form {
		t.Fatalf("form again = %s, %v", raw, err)
	}
	if _, err := Decode[HttpSendInput]([]byte(`{"form":{},"method":"POST","path":"/messages"}`)); err == nil {
		t.Fatal("accepted a form without a field")
	}

	page := `{"count":1,"cursor":"c","missing":{"large_events":2,"large_rows":0,"other":1,"other_reasons":["row_cap"],"read_errors":0,"too_slow":0,"unreadable":0},"rows":[{"a":1}],"stopped":"limit"}`
	out, err := Decode[SearchResult2]([]byte(page))
	if err != nil || out.Cursor != "c" || out.Stopped != "limit" || out.Missing.LargeEvents != 2 || !slices.Equal(out.Missing.OtherReasons, []string{"row_cap"}) {
		t.Fatalf("page = %+v, %v", out, err)
	}
	if raw, err := Canonical(out); err != nil || string(raw) != page {
		t.Fatalf("page again = %s, %v", raw, err)
	}
	if _, err := Decode[SearchResult2]([]byte(strings.Replace(page, `"limit"`, `"tired"`, 1))); err == nil {
		t.Fatal("accepted another reason why the page ended")
	}
}

func TestEntityRead(t *testing.T) {
	want := AdapterOperation{Adapter: "lc", Version: "1", Kind: "read", Inputs: "EntityInput", Outputs: "EntityResult", Receipt: "none"}
	if !reflect.DeepEqual(plainOperation(t, "entity.resolve@1"), want) {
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

func TestProviderEffectInputs(t *testing.T) {
	const id = "bad82409-8f86-457e-a892-fea660a34fa0"
	const stamp = "2026-11-01T01:00:00Z"
	quota := QuotaRaiseInput{Increment: 20, Headroom: 10, Ceiling: 200, CooldownSeconds: 60, EventID: "change", Revision: "1", ExpectedQuota: 100, Desired: 120}
	mail := MailQuarantineInput{MsgUuid: id, Provider: "m365", MailboxID: "account", ExpectedUpdatedAt: stamp, Reason: "reviewed", EventID: "dispatch", Placement: "organization_policy"}
	account := OktaSuspendInput{UserID: "00u12345678901234567", OrgID: "00o12345678901234567", PrincipalID: "00u22345678901234567", ExpectedRevision: stamp, ExpectedStatus: "ACTIVE", EventID: "suspend"}
	sync := TicketSync{Link: TicketLink{CaseNumber: 1, CaseID: id, ProjectID: "12", IssueID: "34", Origin: "jira", Field: "comment", SourceID: "56"}, Plan: TicketPlan{Decision: "send", Cursor: "0", CaseRevision: Hash(nil), JiraRevision: Hash([]byte("v1")), ContentSHA256: Hash([]byte("public")), CaseStatus: "new", JiraStatus: "2"}, EventID: "note"}
	invalid := func(v any, key, change string) string {
		t.Helper()
		raw, err := Canonical(v)
		if err != nil || !strings.Contains(string(raw), key) {
			t.Fatal("missing field", key, err)
		}
		return strings.Replace(string(raw), key, change, 1)
	}
	checkProviderInput(t, quota, invalid(quota, `"revision":"1"`, `"revision":"-1"`))
	checkProviderInput(t, mail, invalid(mail, "organization_policy", "other"))
	checkProviderInput(t, account, invalid(account, "ACTIVE", "INVALID"))
	checkProviderInput(t, sync, invalid(sync, `"origin":"jira"`, `"origin":"other"`))
}

func TestReleaseReservation(t *testing.T) {
	h := Hash([]byte("effect"))
	at := Occurrence{StepID: "apply", Attempt: 1, Path: []PathItem{}}
	for _, kind := range []string{"sensor_quota", "ticket_pair"} {
		job := Job{JobID: h, EffectID: h, At: at, State: "needs_resolution", Revision: "1", HeldReservation: kind}
		raw, err := Canonical(job)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Decode[Job](raw); err != nil || got.HeldReservation != kind {
			t.Fatal("job", err)
		}
		if Validate("Job", []byte(strings.Replace(string(raw), kind, "invalid", 1))) == nil {
			t.Fatal("invalid reservation")
		}
	}
	in := ReconcileRunRequest{JobID: h, RunID: h, EffectID: h, At: at, ExpectedRevision: "1", Outcome: "release_reservation", EvidenceRef: "ops-42", IdempotencyKey: "release"}
	raw, err := Canonical(in)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decode[ReconcileRunRequest](raw); err != nil || got.Outcome != in.Outcome || got.EvidenceRef != in.EvidenceRef {
		t.Fatal(err)
	}
	if Validate("ReconcileRunRequest", []byte(strings.Replace(string(raw), in.Outcome, "retry", 1))) == nil {
		t.Fatal("accepted automatic retry")
	}
}
