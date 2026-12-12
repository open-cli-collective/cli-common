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
	err := refuseRetiredEnv("", get, "EX_PROFILE", "EX_CREDENTIAL_REF")
	if err == nil || !strings.Contains(err.Error(), "EX_CREDENTIAL_REF is no longer read") {
		t.Fatalf("got %v", err)
	}
	if err := refuseRetiredEnv("work", get, "EX_CREDENTIAL_REF"); err != nil {
		t.Fatalf("flag given: %v", err)
	}
	if err := refuseRetiredEnv("", get, "EX_PROFILE"); err != nil {
		t.Fatalf("unset: %v", err)
	}
}

type rec struct {
	Record `yaml:",inline"`
	Other  string
}

func TestRenameKeepsCredentialSegment(t *testing.T) {
	s := Set[rec]{"default": {Other: "x"}, "work": {}}
	get := func(r rec) Record { return r.Record }
	set := func(r *rec, x Record) { r.Record = x }
	if err := RenameKeepingCredentials(s, "default", "owner1", "ex", get, set); err != nil {
		t.Fatal(err)
	}
	if got := s["owner1"].CredentialSegment("owner1"); got != "default" {
		t.Fatalf("segment %q", got)
	}
	if s["owner1"].Other != "x" {
		t.Fatal("settings lost")
	}
	// Renaming again keeps the original segment; renaming back clears it.
	if err := RenameKeepingCredentials(s, "owner1", "owner", "ex", get, set); err != nil {
		t.Fatal(err)
	}
	if got := s["owner"].CredentialSegment("owner"); got != "default" {
		t.Fatalf("segment %q", got)
	}
	if err := RenameKeepingCredentials(s, "owner", "default", "ex", get, set); err != nil {
		t.Fatal(err)
	}
	if s["default"].CredentialProfile != "" {
		t.Fatal("segment not cleared")
	}
	if err := RenameKeepingCredentials(s, "default", "work", "ex", get, set); err == nil {
		t.Fatal("clash accepted")
	}
	if err := RenameKeepingCredentials(s, "nobody", "x", "ex", get, set); err == nil {
		t.Fatal("unknown accepted")
	}
}

func TestSetAddRemove(t *testing.T) {
	s := Set[rec]{}
	if err := s.Add("a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Add("a"); err == nil {
		t.Fatal("dup accepted")
	}
	if err := s.Add(""); err == nil {
		t.Fatal("empty accepted")
	}
	if err := s.Remove("a", "ex"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("a", "ex"); err == nil {
		t.Fatal("missing remove accepted")
	}
}
