// Package profile implements the Collective's required-profile rule
// (scriptability.md §6): every account a CLI acts on is a named profile, and
// every command that touches an account or its credentials is told which one
// with --profile <name>. There is no default profile, no "current" profile,
// and no environment variable or config value that picks one; a lone profile
// is never picked for the caller. A command run without --profile fails at
// once with a usage error (exit 2) that lists the profiles that exist, by
// name only, and says how to pass one.
//
// The package is framework-agnostic (it imports no cobra); profile/profilecmd
// wires it into a cobra tree: the guard every command passes through and the
// `profiles` subcommand.
//
// A profile's name is also its credstore profile segment
// (`<service>/<profile>/<key>`) unless its record says otherwise: a profile
// renamed after its credentials were stored keeps pointing at the old
// segment (Record.CredentialProfile), because renaming a keychain item makes
// macOS ask for a new Always Allow.
package profile

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

// FlagName is the canonical long flag every Collective CLI registers.
const FlagName = "profile"

// FlagUsage is the --profile help text. Its one backquoted word is the
// value name pflag shows (`--profile name`); a second would replace it.
func FlagUsage() string {
	return "The `name` of the profile (one account) this command acts on. Required by every command " +
		"that touches an account or its credentials; there is no default. " +
		"The profiles command lists them."
}

// MaxNameLen is the longest profile name.
const MaxNameLen = 64

// ValidateName checks a profile name: 1 to MaxNameLen ASCII letters, digits,
// `-` or `_` (the credstore segment alphabet), so the name can be a keyring
// profile segment as it is.
func ValidateName(name string) error {
	if name == "" || len(name) > MaxNameLen {
		return &UsageError{Msg: fmt.Sprintf("%q is not a profile name: use 1 to %d letters, digits, `-` or `_`", name, MaxNameLen)}
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		ok := b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_'
		if !ok {
			return &UsageError{Msg: fmt.Sprintf("%q is not a profile name: use 1 to %d letters, digits, `-` or `_`", name, MaxNameLen)}
		}
	}
	return nil
}

// UsageError is a refused or missing profile: exit 2 in the Collective's
// exit-code taxonomy (scriptability.md §3). Remedy, when set, is the command
// that fixes it.
type UsageError struct {
	Msg    string
	Remedy string
}

func (e *UsageError) Error() string {
	if e.Remedy == "" {
		return e.Msg
	}
	return e.Msg + " — " + e.Remedy
}

// ExitCode is 2: a usage error.
func (e *UsageError) ExitCode() int { return 2 }

// ErrProfile matches every error this package returns, for errors.Is.
var ErrProfile = errors.New("profile")

// Is makes errors.Is(err, ErrProfile) true for a UsageError.
func (e *UsageError) Is(target error) bool { return target == ErrProfile }

// CancelledError is a destructive profile command the person declined:
// nothing was changed. Exit 1 (a generic failure, not a usage mistake).
type CancelledError struct{ What string }

func (e *CancelledError) Error() string { return e.What + ": cancelled, nothing changed" }

// ExitCode is 1.
func (e *CancelledError) ExitCode() int { return 1 }

// Is makes errors.Is(err, ErrProfile) true for a CancelledError.
func (e *CancelledError) Is(target error) bool { return target == ErrProfile }

// Require returns the profile a command acts on: given (the --profile
// value), which must name one of configured. Nothing else is consulted. An
// empty given is missing: the error says the command needs --profile, that
// there is no default, and lists the configured names (or, with none, the
// command that adds one).
func Require(given string, configured []string, bin string) (string, error) {
	names := sorted(configured)
	if given == "" {
		msg := "this command acts on an account and needs --profile <name>; there is no default profile"
		if len(names) == 0 {
			return "", &UsageError{
				Msg:    msg + "; no profile is configured",
				Remedy: fmt.Sprintf("add one with `%s profiles add <name>`", bin),
			}
		}
		return "", &UsageError{
			Msg:    msg + "; profiles: " + strings.Join(names, ", "),
			Remedy: fmt.Sprintf("pass one, e.g. `%s --profile %s …`", bin, names[0]),
		}
	}
	if err := ValidateName(given); err != nil {
		return "", err
	}
	for _, n := range names {
		if n == given {
			return given, nil
		}
	}
	return "", Unknown(given, names, bin)
}

// Unknown is the error for a profile name that is not configured.
func Unknown(name string, configured []string, bin string) error {
	names := sorted(configured)
	if len(names) == 0 {
		return &UsageError{
			Msg:    fmt.Sprintf("no profile %q; no profile is configured", name),
			Remedy: fmt.Sprintf("add one with `%s profiles add %s`", bin, name),
		}
	}
	return &UsageError{
		Msg:    fmt.Sprintf("no profile %q; profiles: %s", name, strings.Join(names, ", ")),
		Remedy: fmt.Sprintf("add it with `%s profiles add %s`", bin, name),
	}
}

// RefuseRetiredEnv fails when one of vars (a retired selector such as
// <SERVICE>_CREDENTIAL_REF or <SERVICE>_PROFILE) is set in the process
// environment and --profile was not given, naming the variable, so a script
// that relied on it learns why at once instead of acting on nothing. The
// variable's value is never used.
func RefuseRetiredEnv(given string, vars ...string) error {
	return RefuseRetiredEnvFunc(given, os.Getenv, vars...)
}

// RefuseRetiredEnvFunc is RefuseRetiredEnv reading the environment through
// getenv, for a caller (or a test) that supplies its own.
func RefuseRetiredEnvFunc(given string, getenv func(string) string, vars ...string) error {
	if given != "" {
		return nil
	}
	for _, v := range vars {
		if getenv(v) != "" {
			return &UsageError{
				Msg:    v + " is no longer read: a profile is named on the command line only",
				Remedy: "pass --profile <name> instead",
			}
		}
	}
	return nil
}

func sorted(names []string) []string {
	out := append([]string(nil), names...)
	sort.Strings(out)
	return out
}
