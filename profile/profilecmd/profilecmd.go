// Package profilecmd wires the required-profile rule (package profile) into
// a cobra command tree:
//
//   - Attach adds the persistent --profile flag and the `profiles` command
//     to the root (or Register and New separately).
//   - Check, called first in the root's PersistentPreRunE, refuses every
//     command that touches an account when --profile is missing or unknown,
//     before any keyring or network work. Exempt, by name, are only the
//     root's own help, completion, version, info, self-update and profiles
//     commands; anything deeper (a `mail info`, a `channel info`) needs a
//     profile unless marked with NoProfile.
//
// The guard is on for every command a CLI adds: forgetting to mark a
// command fails closed (it asks for --profile), never open.
package profilecmd

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/open-cli-collective/cli-common/profile"
)

// Annotation is the cobra annotation key NoProfile sets.
const Annotation = "cli-common/profile"

const annotationNone = "none"

// rootExempt are the root's direct children that never touch an account.
var rootExempt = map[string]bool{
	"help":             true,
	"completion":       true,
	"__complete":       true,
	"__completeNoDesc": true,
	"version":          true,
	"info":             true,
	"self-update":      true,
	"profiles":         true,
}

// NoProfile marks cmd and everything under it as touching no account (a
// local cache path, a docs command), so Check lets it run without
// --profile. Returns cmd for chaining.
func NoProfile(cmd *cobra.Command) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[Annotation] = annotationNone
	return cmd
}

// Register adds the persistent --profile flag to root.
func Register(root *cobra.Command) {
	if root.PersistentFlags().Lookup(profile.FlagName) != nil {
		return
	}
	root.PersistentFlags().String(profile.FlagName, "", profile.FlagUsage())
}

// Exempt reports whether cmd touches no account: it or an ancestor is
// marked NoProfile, or it sits under one of the root's own exempt commands,
// or it is the bare root with nothing to run (it prints help).
func Exempt(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[Annotation] == annotationNone {
			return true
		}
		if c.HasParent() && !c.Parent().HasParent() && rootExempt[c.Name()] {
			return true
		}
	}
	return !cmd.HasParent() && cmd.Run == nil && cmd.RunE == nil
}

// Given is the --profile value cmd was run with ("" when absent).
func Given(cmd *cobra.Command) string {
	if f := cmd.Flag(profile.FlagName); f != nil {
		return f.Value.String()
	}
	return ""
}

// Options is what Check needs from the CLI.
type Options struct {
	// Bin is the binary's name, for messages.
	Bin string
	// Configured lists the configured profile names. It is called only for a
	// command that needs a profile, and must read no keyring item.
	Configured func() ([]string, error)
	// RetiredEnv names environment variables that used to select a profile
	// (<SERVICE>_CREDENTIAL_REF, <SERVICE>_PROFILE). Set without --profile
	// they fail naming themselves; their values are never read.
	RetiredEnv []string
	// Getenv reads the environment; nil is os.Getenv.
	Getenv func(string) string
}

// Check is the guard. It returns the profile cmd acts on, or "" for an
// exempt command.
func Check(cmd *cobra.Command, opts Options) (string, error) {
	if Exempt(cmd) {
		return "", nil
	}
	given := Given(cmd)
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if err := profile.RefuseRetiredEnvFunc(given, getenv, opts.RetiredEnv...); err != nil {
		return "", err
	}
	if opts.Configured == nil {
		return "", errors.New("profilecmd.Check: Options.Configured is nil")
	}
	names, err := opts.Configured()
	if err != nil {
		return "", err
	}
	return profile.Require(given, names, opts.Bin)
}

// Lister reads the configured profile names, reading no keyring item.
type Lister interface {
	List() ([]string, error)
}

// Host is what a CLI provides to the `profiles` command. A CLI whose config
// holds a profile.Set implements Add, Rename and Remove with the Set's own
// methods, which keep every profile's credential segment its own.
type Host interface {
	Lister
	// Add records a new profile in config.
	Add(name string) error
	// Rename renames a profile in config; its credentials stay under their
	// keyring names (profile.Set.Rename).
	Rename(from, to string) error
	// Remove deletes the profile's credentials under its credential segment
	// (profile.Set.Remove returns it; never the bare name), then its config
	// entry. Credentials that are already absent count as deleted, so a
	// remove interrupted between the two steps finishes when run again.
	Remove(name string) error
}

// List is `profiles list --json`: profile-list/v1, the same document the
// Rust family prints.
type List struct {
	Schema   string  `json:"schema"`
	Profiles []Entry `json:"profiles"`
}

// Entry is one profile in a List.
type Entry struct {
	Name string `json:"name"`
}

// NewList builds the profile-list/v1 document from names, sorted.
func NewList(names []string) List {
	sorted := append([]string(nil), names...)
	sortStrings(sorted)
	l := List{Schema: "profile-list/v1", Profiles: []Entry{}}
	for _, n := range sorted {
		l.Profiles = append(l.Profiles, Entry{Name: n})
	}
	return l
}

// Attach registers --profile on root and adds the `profiles` command. When
// root has a persistent --json, the list reads that one, so it follows the
// CLI's own output handling; otherwise the list gets a --json of its own.
// Call it after root's persistent flags are registered.
func Attach(root *cobra.Command, bin string, host Host) *cobra.Command {
	Register(root)
	var asJSON JSONFunc
	if root.PersistentFlags().Lookup("json") != nil {
		asJSON = func(cmd *cobra.Command) (bool, error) { return cmd.Flags().GetBool("json") }
	}
	cmd := New(bin, host, asJSON)
	root.AddCommand(cmd)
	return cmd
}

// JSONFunc reports whether a command was asked for JSON output.
type JSONFunc func(*cobra.Command) (bool, error)

// New builds the `profiles` command over host. asJSON tells `profiles list`
// whether to print profile-list/v1; nil gives the list a --json flag of its
// own.
func New(bin string, host Host, asJSON JSONFunc) *cobra.Command {
	root := &cobra.Command{
		Use:   "profiles",
		Short: "List, add, rename and remove profiles (one account each)",
		Long: "Every command that touches an account takes --profile <name>; there is no " +
			"default. These commands manage the profiles and need no --profile.",
	}
	NoProfile(root)
	// Without a RunE, cobra answers an unknown subcommand (a retired
	// `profiles use`) with help and exit 0; refuse it instead.
	root.Args = cobra.ArbitraryArgs
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		return &profile.UsageError{
			Msg:    fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath()),
			Remedy: "the profiles commands are list, add, rename and remove",
		}
	}

	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the profiles by name (profile-list/v1 with --json)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			names, err := host.List()
			if err != nil {
				return err
			}
			doc := NewList(names)
			out := cmd.OutOrStdout()
			wantJSON, err := asJSON(cmd)
			if err != nil {
				return err
			}
			if wantJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(doc)
			}
			if len(doc.Profiles) == 0 {
				_, err := fmt.Fprintf(cmd.ErrOrStderr(), "no profiles; add one with `%s profiles add <name>`\n", bin)
				return err
			}
			for _, e := range doc.Profiles {
				if _, err := fmt.Fprintln(out, e.Name); err != nil {
					return err
				}
			}
			return nil
		},
	}

	add := &cobra.Command{
		Use:   "add <name>",
		Short: "Add a profile; sign it in afterwards with --profile <name>",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := profile.ValidateName(args[0]); err != nil {
				return err
			}
			if err := host.Add(args[0]); err != nil {
				return err
			}
			return note(cmd, "added profile %q\n", args[0])
		},
	}

	rename := &cobra.Command{
		Use:   "rename <from> <to>",
		Short: "Rename a profile; its keychain items keep their names, so no new grant is asked",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := profile.ValidateName(args[1]); err != nil {
				return err
			}
			if err := host.Rename(args[0], args[1]); err != nil {
				return err
			}
			return note(cmd, "renamed profile %q to %q\n", args[0], args[1])
		},
	}

	var force bool
	remove := &cobra.Command{
		Use:     "remove <name>",
		Aliases: []string{"rm"},
		Short:   "Remove a profile and its stored credentials (asks first; --force to skip)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			names, err := host.List()
			if err != nil {
				return err
			}
			found := false
			for _, n := range names {
				found = found || n == name
			}
			if !found {
				return profile.Unknown(name, names, bin)
			}
			if !force {
				ok, err := Confirm(cmd.InOrStdin(), cmd.ErrOrStderr(),
					fmt.Sprintf("Remove profile %q and its stored credentials?", name))
				if err != nil {
					return err
				}
				if !ok {
					return &profile.CancelledError{What: fmt.Sprintf("removing profile %q", name)}
				}
			}
			if err := host.Remove(name); err != nil {
				return err
			}
			return note(cmd, "removed profile %q\n", name)
		},
	}
	remove.Flags().BoolVar(&force, "force", false, "Remove without asking")

	if asJSON == nil {
		list.Flags().Bool("json", false, "Print profile-list/v1 JSON")
		asJSON = func(cmd *cobra.Command) (bool, error) { return cmd.Flags().GetBool("json") }
	}
	root.AddCommand(list, add, rename, remove)
	return root
}

func note(cmd *cobra.Command, format string, args ...any) error {
	_, err := fmt.Fprintf(cmd.ErrOrStderr(), format, args...)
	return err
}

// Confirm asks prompt on w and reads one line from r: true only for y/yes.
// A stdin that is not a terminal cannot be asked: that is a usage error
// naming --force, so a script never hangs on a prompt nobody answers. End
// of input is a no.
func Confirm(r io.Reader, w io.Writer, prompt string) (bool, error) {
	if f, ok := r.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
			return false, &profile.UsageError{
				Msg:    "cannot ask for confirmation: stdin is not a terminal",
				Remedy: "pass --force",
			}
		}
	}
	if _, err := fmt.Fprintf(w, "%s [y/N] ", prompt); err != nil {
		return false, err
	}
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("reading the answer: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

func sortStrings(s []string) { sort.Strings(s) }
