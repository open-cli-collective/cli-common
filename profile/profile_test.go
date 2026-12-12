package profile

import (
	"errors"
	"strings"
	"testing"
)

func TestRequireMissingListsNamesAndHasNoDefault(t *testing.T) {
	_, err := Require("", []string{"work", "home"}, "ex")
	var ue *UsageError
	if !errors.As(err, &ue) || ue.ExitCode() != 2 {
		t.Fatalf("want usage error, got %v", err)
	}
	for _, want := range []string{"--profile <name>", "no default profile", "profiles: home, work", "ex --profile home"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q missing from %q", want, err.Error())
		}
	}
	if !errors.Is(err, ErrProfile) {
		t.Error("errors.Is(ErrProfile) false")
	}
}

func TestALoneProfileIsNeverPicked(t *testing.T) {
	if _, err := Require("", []string{"only"}, "ex"); err == nil {
		t.Fatal("a lone profile was picked")
	}
}

func TestNoneConfiguredNamesProfilesAdd(t *testing.T) {
	_, err := Require("", nil, "ex")
	if err == nil || !strings.Contains(err.Error(), "ex profiles add <name>") {
		t.Fatalf("got %v", err)
	}
}

func TestRequireNamed(t *testing.T) {
	got, err := Require("work", []string{"work", "home"}, "ex")
	if err != nil || got != "work" {
		t.Fatalf("got %q %v", got, err)
	}
	_, err = Require("nope", []string{"work"}, "ex")
	if err == nil || !strings.Contains(err.Error(), `no profile "nope"; profiles: work`) {
		t.Fatalf("got %v", err)
	}
	if _, err := Require("a/b", []string{"a/b"}, "ex"); err == nil {
		t.Fatal("bad name accepted")
	}
}

func TestRetiredEnvIsRefusedByNameAndNeverRead(t *testing.T) {
	env := map[string]string{"EX_CREDENTIAL_REF": "ex/work"}
	get := func(k string) string { return env[k] }
	err := RefuseRetiredEnvFunc("", get, "EX_PROFILE", "EX_CREDENTIAL_REF")
	if err == nil || !strings.Contains(err.Error(), "EX_CREDENTIAL_REF is no longer read") {
		t.Fatalf("got %v", err)
	}
	if err := RefuseRetiredEnvFunc("work", get, "EX_CREDENTIAL_REF"); err != nil {
		t.Fatalf("flag given: %v", err)
	}
	if err := RefuseRetiredEnvFunc("", get, "EX_PROFILE"); err != nil {
		t.Fatalf("unset: %v", err)
	}
}

type rec struct {
	Record `yaml:",inline"`
	Other  string
}

type recs = Set[rec, *rec]

func seg(t *testing.T, s recs, name string) string {
	t.Helper()
	got, err := s.Segment(name, "ex")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRenameKeepsTheCredentialSegment(t *testing.T) {
	s := recs{"default": {Other: "x"}, "work": {}}
	if err := s.Rename("default", "owner1", "ex"); err != nil {
		t.Fatal(err)
	}
	if got := seg(t, s, "owner1"); got != "default" {
		t.Fatalf("segment %q", got)
	}
	if s["owner1"].Other != "x" {
		t.Fatal("settings lost")
	}
	// Renaming again keeps the original segment; renaming back clears it.
	if err := s.Rename("owner1", "owner", "ex"); err != nil {
		t.Fatal(err)
	}
	if got := seg(t, s, "owner"); got != "default" {
		t.Fatalf("segment %q", got)
	}
	if err := s.Rename("owner", "default", "ex"); err != nil {
		t.Fatal(err)
	}
	if s["default"].CredentialProfile != "" {
		t.Fatal("segment not cleared")
	}
	if err := s.Rename("default", "work", "ex"); err == nil {
		t.Fatal("clash accepted")
	}
	if err := s.Rename("nobody", "x", "ex"); err == nil {
		t.Fatal("unknown accepted")
	}
}

func TestNoTwoProfilesShareACredentialSegment(t *testing.T) {
	s := recs{"work": {}, "home": {}}
	if err := s.Rename("work", "job", "ex"); err != nil {
		t.Fatal(err)
	}
	// `work` is free as a name, but `job`'s credentials live under it.
	if err := s.Add("work"); err == nil {
		t.Fatal("add over a renamed profile's segment accepted")
	}
	if err := s.Rename("home", "work", "ex"); err == nil {
		t.Fatal("rename onto a renamed profile's segment accepted")
	}
	got, err := s.Remove("job", "ex")
	if err != nil || got != "work" {
		t.Fatalf("remove returned segment %q, %v; want the credential segment", got, err)
	}
	if err := s.Add("work"); err != nil {
		t.Fatalf("segment freed by the remove: %v", err)
	}
}

func TestSetAddRemove(t *testing.T) {
	s := recs{}
	if err := s.Add("a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Add("a"); err == nil {
		t.Fatal("dup accepted")
	}
	if err := s.Add(""); err == nil {
		t.Fatal("empty accepted")
	}
	if got, err := s.Remove("a", "ex"); err != nil || got != "a" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := s.Remove("a", "ex"); err == nil {
		t.Fatal("missing remove accepted")
	}
}

func TestFlagUsageNamesNoValueForPflag(t *testing.T) {
	if n := strings.Count(FlagUsage(), "`"); n != 2 {
		t.Fatalf("want one backquoted value name, got %d backquotes: %q", n, FlagUsage())
	}
}
