package profilecmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/open-cli-collective/cli-common/profile"
)

type host struct{ set profile.Set[profile.Record] }

func (h *host) Bin() string             { return "ex" }
func (h *host) List() ([]string, error) { return h.set.Names(), nil }
func (h *host) Add(n string) error      { return h.set.Add(n) }
func (h *host) Rename(f, t string) error {
	return profile.RenameKeepingCredentials(h.set, f, t, "ex",
		func(r profile.Record) profile.Record { return r },
		func(r *profile.Record, x profile.Record) { *r = x })
}
func (h *host) Remove(n string) error { return h.set.Remove(n, "ex") }

// tree builds a root with an account command, a local one, and profiles.
func tree(h *host) (*cobra.Command, *string) {
	acted := new(string)
	root := &cobra.Command{Use: "ex", SilenceUsage: true, SilenceErrors: true}
	Register(root)
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		p, err := Check(cmd, "ex", h.List, "EX_TEST_RETIRED_REF")
		*acted = p
		return err
	}
	mail := &cobra.Command{Use: "mail", RunE: func(*cobra.Command, []string) error { return nil }}
	local := NoProfile(&cobra.Command{Use: "cache-path", RunE: func(*cobra.Command, []string) error { return nil }})
	version := &cobra.Command{Use: "version", RunE: func(*cobra.Command, []string) error { return nil }}
	root.AddCommand(mail, local, version, New(h))
	return root, acted
}

func run(root *cobra.Command, args ...string) (string, error) {
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestAccountCommandNeedsProfile(t *testing.T) {
	h := &host{set: profile.Set[profile.Record]{"work": {}, "home": {}}}
	root, _ := tree(h)
	_, err := run(root, "mail")
	if err == nil || !strings.Contains(err.Error(), "profiles: home, work") {
		t.Fatalf("got %v", err)
	}
	root, acted := tree(h)
	if _, err := run(root, "mail", "--profile", "work"); err != nil || *acted != "work" {
		t.Fatalf("got %q %v", *acted, err)
	}
	root, _ = tree(h)
	if _, err := run(root, "--profile", "nope", "mail"); err == nil {
		t.Fatal("unknown accepted")
	}
}

func TestExemptCommandsRunWithoutProfile(t *testing.T) {
	h := &host{set: profile.Set[profile.Record]{"work": {}}}
	for _, args := range [][]string{{"cache-path"}, {"version"}, {"profiles", "list"}, {"help"}} {
		root, _ := tree(h)
		if _, err := run(root, args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestRetiredEnvFailsNamingItself(t *testing.T) {
	t.Setenv("EX_TEST_RETIRED_REF", "ex/work")
	h := &host{set: profile.Set[profile.Record]{"work": {}}}
	root, _ := tree(h)
	_, err := run(root, "mail")
	if err == nil || !strings.Contains(err.Error(), "EX_TEST_RETIRED_REF is no longer read") {
		t.Fatalf("got %v", err)
	}
}

func TestProfilesSubcommands(t *testing.T) {
	h := &host{set: profile.Set[profile.Record]{"default": {}}}
	root, _ := tree(h)
	if _, err := run(root, "profiles", "add", "home"); err != nil {
		t.Fatal(err)
	}
	root, _ = tree(h)
	if _, err := run(root, "profiles", "rename", "default", "owner1"); err != nil {
		t.Fatal(err)
	}
	if h.set["owner1"].CredentialSegment("owner1") != "default" {
		t.Fatal("rename moved the credential segment")
	}
	root, _ = tree(h)
	out, err := run(root, "profiles", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	want := `"schema": "profile-list/v1"`
	if !strings.Contains(out, want) || !strings.Contains(out, `"name": "owner1"`) {
		t.Fatalf("list: %s", out)
	}
	root, _ = tree(h)
	if _, err := run(root, "profiles", "rm", "home", "--force"); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.set["home"]; ok {
		t.Fatal("not removed")
	}
	root, _ = tree(h)
	if _, err := run(root, "profiles", "rm", "nobody", "--force"); err == nil {
		t.Fatal("unknown removed")
	}
}
