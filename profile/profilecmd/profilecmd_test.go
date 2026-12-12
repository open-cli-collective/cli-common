package profilecmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/open-cli-collective/cli-common/profile"
)

type rec struct {
	profile.Record `yaml:",inline"`
}

type host struct {
	set     profile.Set[rec, *rec]
	removed []string
}

func (h *host) List() ([]string, error) { return h.set.Names(), nil }
func (h *host) Add(n string) error      { return h.set.Add(n) }
func (h *host) Rename(f, t string) error {
	return h.set.Rename(f, t, "ex")
}
func (h *host) Remove(n string) error {
	seg, err := h.set.Remove(n, "ex")
	h.removed = append(h.removed, seg)
	return err
}

func newHost(names ...string) *host {
	h := &host{set: profile.Set[rec, *rec]{}}
	for _, n := range names {
		h.set[n] = rec{}
	}
	return h
}

// tree builds a root with an account command, a nested `mail info`, a
// local command, a version command, and profiles.
func tree(h *host, env map[string]string) (*cobra.Command, *string) {
	acted := new(string)
	root := &cobra.Command{Use: "ex", SilenceUsage: true, SilenceErrors: true}
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		p, err := Check(cmd, Options{
			Bin:        "ex",
			Configured: h.List,
			RetiredEnv: []string{"EX_CREDENTIAL_REF"},
			Getenv:     func(k string) string { return env[k] },
		})
		*acted = p
		return err
	}
	run := func(*cobra.Command, []string) error { return nil }
	mail := &cobra.Command{Use: "mail", RunE: run}
	mail.AddCommand(&cobra.Command{Use: "info", RunE: run})
	local := NoProfile(&cobra.Command{Use: "cache-path", RunE: run})
	version := &cobra.Command{Use: "version", RunE: run}
	info := &cobra.Command{Use: "info", RunE: run}
	selfUpdate := &cobra.Command{Use: "self-update", RunE: run}
	root.AddCommand(mail, local, version, info, selfUpdate)
	Attach(root, "ex", h)
	return root, acted
}

func run(root *cobra.Command, stdin string, args ...string) (string, string, error) {
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), errOut.String(), err
}

func TestAccountCommandNeedsProfile(t *testing.T) {
	h := newHost("work", "home")
	root, _ := tree(h, nil)
	_, _, err := run(root, "", "mail")
	if err == nil || !strings.Contains(err.Error(), "profiles: home, work") {
		t.Fatalf("got %v", err)
	}
	root, acted := tree(h, nil)
	if _, _, err := run(root, "", "mail", "--profile", "work"); err != nil || *acted != "work" {
		t.Fatalf("got %q %v", *acted, err)
	}
	root, _ = tree(h, nil)
	if _, _, err := run(root, "", "--profile", "nope", "mail"); err == nil {
		t.Fatal("unknown accepted")
	}
}

func TestANestedCommandNamedLikeAnExemptOneStillNeedsAProfile(t *testing.T) {
	root, _ := tree(newHost("work"), nil)
	if _, _, err := run(root, "", "mail", "info"); err == nil {
		t.Fatal("`mail info` ran without --profile")
	}
}

func TestExemptCommandsRunWithoutProfile(t *testing.T) {
	for _, args := range [][]string{
		{"cache-path"}, {"version"}, {"info"}, {"self-update"}, {"profiles", "list"}, {"help"},
		{"completion", "bash"}, {"__complete", ""}, {"__completeNoDesc", ""}, {},
	} {
		root, _ := tree(newHost("work"), nil)
		if _, _, err := run(root, "", args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestExemptIsByNameOnlyAtTheRoot(t *testing.T) {
	root, _ := tree(newHost("work"), nil)
	find := func(path ...string) *cobra.Command {
		c, _, err := root.Find(path)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if Exempt(find("mail", "info")) {
		t.Error("`mail info` exempt")
	}
	if !Exempt(find("info")) {
		t.Error("root `info` not exempt")
	}
	if !Exempt(root) {
		t.Error("bare root (prints help) not exempt")
	}
}

func TestNewWithItsOwnJSONFlag(t *testing.T) {
	root := &cobra.Command{Use: "ex", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(New("ex", newHost("work"), nil))
	out, _, err := run(root, "", "profiles", "list", "--json")
	if err != nil || !strings.Contains(out, "profile-list/v1") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestRetiredEnvFailsNamingItself(t *testing.T) {
	root, _ := tree(newHost("work"), map[string]string{"EX_CREDENTIAL_REF": "ex/work"})
	_, _, err := run(root, "", "mail")
	if err == nil || !strings.Contains(err.Error(), "EX_CREDENTIAL_REF is no longer read") {
		t.Fatalf("got %v", err)
	}
}

func TestProfilesAddRenameList(t *testing.T) {
	h := newHost("default")
	root, _ := tree(h, nil)
	if _, _, err := run(root, "", "profiles", "add", "home"); err != nil {
		t.Fatal(err)
	}
	root, _ = tree(h, nil)
	if _, _, err := run(root, "", "profiles", "rename", "default", "owner1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.set.Segment("owner1", "ex"); got != "default" {
		t.Fatalf("rename moved the credential segment to %q", got)
	}
	root, _ = tree(h, nil)
	out, _, err := run(root, "", "profiles", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"schema": "profile-list/v1"`) || !strings.Contains(out, `"name": "owner1"`) {
		t.Fatalf("list: %s", out)
	}
	root, _ = tree(h, nil)
	out, errOut, err := run(root, "", "profiles", "list")
	if err != nil || out != "home\nowner1\n" || errOut != "" {
		t.Fatalf("text list: %q %q %v", out, errOut, err)
	}
	root, _ = tree(newHost(), nil)
	out, errOut, _ = run(root, "", "profiles", "list")
	if out != "" || !strings.Contains(errOut, "ex profiles add <name>") {
		t.Fatalf("empty list: %q %q", out, errOut)
	}
}

func TestAGlobalJSONFlagIsTheOneTheListReads(t *testing.T) {
	h := newHost("work")
	root := &cobra.Command{Use: "ex", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().Bool("json", false, "global")
	Attach(root, "ex", h)
	out, _, err := run(root, "", "--json", "profiles", "list")
	if err != nil || !strings.Contains(out, "profile-list/v1") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestRemoveAsksAndOnlyYesRemoves(t *testing.T) {
	for _, tc := range []struct {
		answer  string
		removed bool
	}{{"n\n", false}, {"\n", false}, {"", false}, {"nope\n", false}, {"y\n", true}, {"YES\n", true}} {
		h := newHost("work", "home")
		root, _ := tree(h, nil)
		_, _, err := run(root, tc.answer, "profiles", "rm", "work")
		_, still := h.set["work"]
		if tc.removed {
			if err != nil || still || len(h.removed) != 1 || h.removed[0] != "work" {
				t.Errorf("%q: err %v still %v removed %v", tc.answer, err, still, h.removed)
			}
			continue
		}
		var c *profile.CancelledError
		if !errors.As(err, &c) || c.ExitCode() != 1 || !still || len(h.removed) != 0 {
			t.Errorf("%q: err %v still %v removed %v", tc.answer, err, still, h.removed)
		}
	}
	h := newHost("work")
	root, _ := tree(h, nil)
	if _, _, err := run(root, "", "profiles", "rm", "nobody", "--force"); err == nil {
		t.Fatal("unknown removed")
	}
}

func TestConfirmRefusesAStdinThatIsNotATerminal(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	ok, err := Confirm(f, &bytes.Buffer{}, "sure?")
	if ok || err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestProfileFlagHelpShowsItsValueAsAName(t *testing.T) {
	root := &cobra.Command{Use: "ex"}
	Register(root)
	f := root.PersistentFlags().Lookup("profile")
	if name, _ := pflag.UnquoteUsage(f); name != "name" {
		t.Fatalf("value name %q", name)
	}
}

func TestAnUnknownProfilesSubcommandIsAUsageError(t *testing.T) {
	root, _ := tree(newHost("work"), nil)
	_, _, err := run(root, "", "profiles", "use", "work")
	var u *profile.UsageError
	if !errors.As(err, &u) || !strings.Contains(err.Error(), `"use"`) {
		t.Fatalf("got %v", err)
	}
	for _, sub := range []string{"list", "add", "rename", "remove"} {
		if !strings.Contains(u.Remedy, sub) {
			t.Errorf("remedy %q does not name %q", u.Remedy, sub)
		}
	}
}

func TestBareProfilesPrintsItsHelp(t *testing.T) {
	root, _ := tree(newHost("work"), nil)
	out, _, err := run(root, "", "profiles")
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"list", "add", "rename", "remove"} {
		if !strings.Contains(out, sub) {
			t.Errorf("help does not list %q:\n%s", sub, out)
		}
	}
}
