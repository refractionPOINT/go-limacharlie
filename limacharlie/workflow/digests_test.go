package workflow

import (
	"encoding/json"
	"testing"
)

// The vectors are produced by an independent Python implementation.
func TestDigestVectors(t *testing.T) {
	var v struct {
		Package struct {
			Entries, Shuffled []SourceEntry
			Invalid           [][]SourceEntry
			PackageSHA256     string `json:"package_sha256"`
		}
		Profile []struct {
			Profile       json.RawMessage
			ProfileSHA256 string `json:"profile_sha256"`
		}
		PolicyIntent []struct {
			Policy       json.RawMessage
			IntentSHA256 string `json:"intent_sha256"`
		} `json:"policy_intent"`
	}
	mustJSON(VectorsJSON(), &v)
	for _, entries := range [][]SourceEntry{v.Package.Entries, v.Package.Shuffled} {
		if got, err := PackageID(entries); err != nil || got != v.Package.PackageSHA256 {
			t.Fatal(got, err)
		}
	}
	for _, entries := range v.Package.Invalid {
		if _, err := PackageID(entries); err == nil {
			t.Fatal(entries)
		}
	}
	if len(v.Profile) == 0 || len(v.PolicyIntent) == 0 {
		t.Fatal("missing vectors")
	}
	for _, x := range v.Profile {
		if got, err := ProfileDigest(x.Profile); err != nil || got != x.ProfileSHA256 {
			t.Fatal(string(x.Profile), got, err)
		}
	}
	for _, x := range v.PolicyIntent {
		if got, err := PolicyIntent(x.Policy); err != nil || got != x.IntentSHA256 {
			t.Fatal(string(x.Policy), got, err)
		}
	}
	// A live control alone never changes intent; a grant does.
	if v.PolicyIntent[0].IntentSHA256 != v.PolicyIntent[1].IntentSHA256 || v.PolicyIntent[0].IntentSHA256 == v.PolicyIntent[2].IntentSHA256 {
		t.Fatal("intent normalization")
	}
}
