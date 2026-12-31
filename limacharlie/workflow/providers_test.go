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

func TestEntityReads(t *testing.T) {
	for name, models := range map[string][2]string{
		"entity.resolve@2":  {"EntityResolveInput", "EntityResolved"},
		"entity.get@1":      {"EntityGetInput", "EntityCard"},
		"entity.activity@1": {"EntityActivityInput", "EntityActivity"},
	} {
		got := plainOperation(t, name)
		if len(got.OptionalPermissions) == 0 {
			t.Errorf("%s: no optional permissions", name)
		}
		got.OptionalPermissions = nil
		want := AdapterOperation{Adapter: "lc", Version: "1", Kind: "read", Inputs: models[0], Outputs: models[1], Receipt: "none"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	const at = 1700000000000
	for _, tc := range []struct {
		in EntityResolveInput
		ok bool
	}{
		{EntityResolveInput{Value: "192.0.2.1", AtMS: at}, true},
		{EntityResolveInput{Type: "hostname", Value: strings.Repeat("é", 512)}, true},
		{EntityResolveInput{Type: "hostname", Value: strings.Repeat("é", 513)}, false},
		{EntityResolveInput{Type: "name", Value: "desk"}, false},
		{EntityResolveInput{Value: "host\n"}, false},
	} {
		raw, err := Canonical(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate("EntityResolveInput", raw); (err == nil) != tc.ok {
			t.Errorf("%.60s: %v", raw, err)
		}
	}
	const answer = `{"candidates":[{"approximate":true,"confidence":"possible","entity_id":"eh_abc","kind":"host","via_type":"hostname"}],"confirmed_count":0,"freshness":[{"source":"okta","stale":true}],"logons_status":"no_permission","observed_at_ms":1700000000000,"outcome":"possible","possible_count":1}`
	v, err := Decode[EntityResolved]([]byte(answer))
	if err != nil || v.Outcome != "possible" || v.EntityID != "" || len(v.Candidates) != 1 {
		t.Fatalf("%+v, %v", v, err)
	}
	if raw, err := Canonical(v); err != nil || string(raw) != answer {
		t.Fatalf("again: %s, %v", raw, err)
	}
	if _, err := Decode[EntityResolved]([]byte(strings.Replace(answer, "eh_abc", "EH_ABC", 1))); err == nil {
		t.Error("accepted an ID that no entity has")
	}
}

// An answer keeps its form, and one whose fields contradict each other is no answer.
func TestEntityAnswers(t *testing.T) {
	const (
		one     = `{"approximate":false,"candidates":[{"approximate":false,"confidence":"authoritative","entity_id":"eu_abc","kind":"user","via_type":"email"}],"confidence":"authoritative","confirmed_count":1,"entity_id":"eu_abc","freshness":[],"kind":"user","logons_status":"ok","observed_at_ms":1,"outcome":"matched","possible_count":0}`
		card    = `{"cloud":[],"emails":["ann@example.com"],"entity_id":"eu_abc","freshness":[],"identifiers":[{"confidence":"authoritative","type":"email","value":"ann@example.com"}],"kind":"user","logons":[],"logons_status":"ok","observed_at_ms":1,"outcome":"found","related":[],"sensor_ids":[]}`
		seen    = `{"complete":true,"entity_id":"eu_abc","findings":{"items":[],"more":false,"status":"ok"},"logons_status":"ok","observed_at_ms":2,"outcome":"found","since_ms":1,"until_ms":2}`
		located = `{"attribution":{"text":"DB-IP","url":"https://db-ip.com"},"data_version":"2026-12","results":[{"asn":64500,"country_code":"CA","is_eu":false},{"scope":"invalid"}]}`
	)
	for _, tc := range []struct {
		again    func([]byte) (any, error)
		model    string
		text     string
		old, new string
	}{
		{decoded[EntityResolved], "EntityResolved", one, "", ""},
		{decoded[EntityResolved], "EntityResolved", one, `"entity_id":"eu_abc","freshness"`, `"freshness"`},
		{decoded[EntityResolved], "EntityResolved", one, `"approximate":false,"candidates"`, `"candidates"`},
		{decoded[EntityResolved], "EntityResolved", one, `"outcome":"matched"`, `"outcome":"none"`},
		{decoded[EntityResolved], "EntityResolved", one, `"confirmed_count":1`, `"confirmed_count":2`},
		{decoded[EntityCard], "EntityCard", card, "", ""},
		{decoded[EntityCard], "EntityCard", card, `"entity_id":"eu_abc",`, ``},
		{decoded[EntityCard], "EntityCard", card, `"outcome":"found"`, `"outcome":"none"`},
		{decoded[EntityActivity], "EntityActivity", seen, "", ""},
		{decoded[EntityActivity], "EntityActivity", seen, `"entity_id":"eu_abc",`, ``},
		{decoded[IpLocateResult], "IpLocateResult", located, "", ""},
	} {
		text := strings.Replace(tc.text, tc.old, tc.new, 1)
		right := tc.old == tc.new
		v, err := tc.again([]byte(text))
		if _, _, project := ProjectAnswer(tc.model, []byte(text)); (project == nil) != right || (err == nil) != right {
			t.Errorf("%s with %s: %v, %v", tc.model, tc.new, err, project)
			continue
		}
		if !right {
			continue
		}
		if raw, err := Canonical(v); err != nil || string(raw) != text {
			t.Errorf("%s again: %s, %v", tc.model, raw, err)
		}
	}
}

// A later service can have another outcome. Its answer is read, and only a value that a
// person writes has to be one that is known.
func TestLaterEntityOutcomes(t *testing.T) {
	for model, text := range map[string]string{
		"EntityResolved": `{"candidates":[],"confirmed_count":0,"freshness":[],"logons_status":"ok","observed_at_ms":1,"outcome":"later","possible_count":0}`,
		"EntityCard":     `{"entity_id":"eu_abc","freshness":[],"logons_status":"ok","observed_at_ms":1,"outcome":"later"}`,
		"EntityActivity": `{"complete":false,"entity_id":"eu_abc","logons_status":"ok","observed_at_ms":1,"outcome":"later"}`,
	} {
		if _, _, err := ProjectAnswer(model, []byte(text)); err != nil {
			t.Errorf("%s as a reply: %v", model, err)
		}
		if Validate(model, []byte(text)) == nil {
			t.Errorf("%s: an unknown outcome is accepted where a person writes it", model)
		}
	}
}

func decoded[T any](raw []byte) (any, error) { return Decode[T](raw) }

func TestEntityAndLocateInputs(t *testing.T) {
	for _, tc := range []struct {
		model, text string
		ok          bool
	}{
		{"EntityGetInput", `{"entity_id":"eh_abc","logon_days":365}`, true},
		{"EntityGetInput", `{"entity_id":"eh_abc","logon_days":0}`, false},
		{"EntityGetInput", `{"entity_id":"abc"}`, false},
		{"EntityActivityInput", `{"entity_id":"eu_abc","since_ms":1000,"sources":["email","sensors"]}`, true},
		{"EntityActivityInput", `{"entity_id":"eu_abc","sources":["email","detections","sensors","findings","email"]}`, false},
		{"EntityActivityInput", `{"entity_id":"eu_abc","sources":[]}`, false},
		{"IpLocateInput", `{"fields":["asn"],"ips":["192.0.2.1","no address"]}`, true},
		{"IpLocateInput", `{"fields":["mood"],"ips":["192.0.2.1"]}`, false},
		{"IpLocateInput", `{"fields":["asn"]}`, false},
	} {
		if err := Validate(tc.model, []byte(tc.text)); (err == nil) != tc.ok {
			t.Errorf("%s %s: %v", tc.model, tc.text, err)
		}
	}
	op := plainOperation(t, "ip.locate@1")
	if op.Limits["addresses"] != 1000 || op.Limits["asn_bytes"] != 20 || op.Outputs != "IpLocateResult" {
		t.Errorf("%+v", op)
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
