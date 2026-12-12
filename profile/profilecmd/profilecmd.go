// Package profilecmd wires the required-profile rule (package profile) into
// a cobra command tree:
//
//   - Register adds the persistent --profile flag to the root.
//   - Check, called first in the root's PersistentPreRunE, refuses every
//     command that touches an account when --profile is missing or unknown,
//     before any keyring or network work. Commands that touch no account are
//     exempt: help, completion, version, info, self-update, the `profiles`
//     tree, and any command marked with NoProfile.
//   - New builds `profiles list|add|rename|remove` over a CLI's Host.
//
// The guard is on by default for every command a CLI adds: forgetting to
// mark a command fails closed (it asks for --profile), never open.
package profilecmd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/open-cli-collective/cli-common/profile"
)

// Annotation is the cobra annotation key NoProfile sets.
const Annotation = "cli-common/profile"

// annotationNone marks a command (and its subtree) as touching no account.
const annotationNone = "none"

// exemptNames are commands that never touch an account, wherever they sit.
var exemptNames = map[string]bool{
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
// local cache read, a docs command), so Check lets it run without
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

// Exempt reports whether cmd touches no account.
func Exempt(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[Annotation] == annotationNone {
			return true
		}
		if c.HasParent() && exemptNames[c.Name()] {
			return true
		}
	}
	// The bare root with nothing to run prints help.
	return !cmd.HasParent() && cmd.Run == nil && cmd.RunE == nil
}

// Given is the --profile value cmd was run with ("" when absent).
func Given(cmd *cobra.Command) string {
	if f := cmd.Flag(profile.FlagName); f != nil {
		return f.Value.String()
	}
	return ""
}

// Check is the guard. It returns the profile cmd acts on, or "" for an
// exempt command. configured lists the configured profile names; it is
// called only for a command that needs one, and must read no keyring item.
// retiredEnv names environment variables that used to select a profile
// (<SERVICE>_CREDENTIAL_REF, <SERVICE>_PROFILE): set without --profile, they
// fail naming themselves, and are never read for a value.
func Check(cmd *cobra.Command, bin string, configured func() ([]string, error), retiredEnv ...string) (string, error) {
	if Exempt(cmd) {
		return "", nil
	}
	given := Given(cmd)
	if err := profile.RefuseRetiredEnv(given, retiredEnv...); err != nil {
		return "", err
	}
	names, err := configured()
	if err != nil {
		return "", err
	}
	return profile.Require(given, names, bin)
}

// Host is what a CLI provides to the `profiles` command.
type Host interface {
	// Bin is the binary's name, for messages.
	Bin() string
	// List returns the configured profile names. It reads no keyring item.
	List() ([]string, error)
	// Add records a new profile in config.
	Add(name string) error
	// Rename renames a profile in config. Its credentials stay under their
	// keyring names (profile.RenameKeepingCredentials), so nothing asks for
	// a new grant.
	Rename(from, to string) error
	// Remove deletes the profile's credentials, then its config entry.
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

// NewList builds the profile-list/v1 document from names (sorted here).
func NewList(names []string) List {
	set := profile.Set[struct{}]{}
	for _, n := range names {
		set[n] = struct{}{}
	}
	l := List{Schema: "profile-list/v1", Profiles: []Entry{}}
	for _, n := range set.Names() {
		l.Profiles = append(l.Profiles, Entry{Name: n})
	}
	return l
}

// New builds the `profiles` command over host.
func New(host Host) *cobra.Command {
	bin := host.Bin()
	root := &cobra.Command{
		Use:   "profiles",
		Short: "List, add, rename and remove profiles (one account each)",
		Long: "Every command that touches an account takes --profile <name>; there is no " +
			"default. These commands manage the profiles and need no --profile.",
	}
	NoProfile(root)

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
			asJSON := false
			if f := cmd.Flag("json"); f != nil {
				asJSON = f.Value.String() == "true"
			}
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(doc)
			}
			if len(doc.Profiles) == 0 {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "no profiles; add one with `%s profiles add <name>`\n", bin)
				return nil
			}
			for _, e := range doc.Profiles {
				_, _ = fmt.Fprintln(out, e.Name)
			}
			return nil
		},
	}
	// A CLI with a global --json gets it through inheritance; otherwise the
	// list carries its own.
	list.Flags().Bool("json", false, "Print profile-list/v1 JSON")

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
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "added profile %q\n", args[0])
			return nil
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
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "renamed profile %q to %q\n", args[0], args[1])
			return nil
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
				ok, err := confirm(cmd.InOrStdin(), cmd.ErrOrStderr(),
					fmt.Sprintf("Remove profile %q and its stored credentials?", name))
				if err != nil {
					return err
				}
				if !ok {
					return &profile.UsageError{Msg: "cancelled", Remedy: "pass --force to remove without asking"}
				}
			}
			if err := host.Remove(name); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "removed profile %q\n", name)
			return nil
		},
	}
	remove.Flags().BoolVar(&force, "force", false, "Remove without asking")

	root.AddCommand(list, add, rename, remove)
	return root
}

// confirm asks on w and reads one line from r; it refuses when r is not a
// terminal, so a script never hangs on a prompt nobody answers.
func confirm(r io.Reader, w io.Writer, prompt string) (bool, error) {
	if f, ok := r.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
			return false, &profile.UsageError{
				Msg:    "cannot ask for confirmation: stdin is not a terminal",
				Remedy: "pass --force",
			}
		}
	}
	_, _ = fmt.Fprintf(w, "%s [y/N] ", prompt)
	line, _ := bufio.NewReader(r).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}
