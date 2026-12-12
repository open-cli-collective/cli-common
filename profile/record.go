package profile

import (
	"fmt"
	"sort"
)

// Record is what the profile package needs in a CLI's per-profile config
// entry. A CLI embeds it in its own profile struct (`yaml:",inline"`).
type Record struct {
	// CredentialProfile is the credstore profile segment holding this
	// profile's credentials when it differs from the profile's name: set by
	// a rename, so the keychain items keep their names and their grants.
	CredentialProfile string `yaml:"credential_profile,omitempty" json:"credential_profile,omitempty"`
}

// CredentialSegment is the credstore profile segment for profile name.
func (r Record) CredentialSegment(name string) string {
	if r.CredentialProfile != "" {
		return r.CredentialProfile
	}
	return name
}

// Set is the configured profiles as a map from name to the CLI's record
// type. The functions below are the config half of `profiles add`, `rename`
// and `remove`; the CLI moves or deletes credentials itself.
type Set[R any] map[string]R

// Names returns the configured names, sorted.
func (s Set[R]) Names() []string {
	out := make([]string, 0, len(s))
	for n := range s {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Add records name with a zero record. Exists already is a usage error.
func (s Set[R]) Add(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if _, ok := s[name]; ok {
		return &UsageError{Msg: fmt.Sprintf("profile %q exists already", name)}
	}
	var zero R
	s[name] = zero
	return nil
}

// Rename moves from's record to to. The caller sets the credential segment
// on the moved record (see RenameKeepingCredentials) so nothing in the
// keyring is renamed.
func (s Set[R]) Rename(from, to, bin string) error {
	if err := ValidateName(to); err != nil {
		return err
	}
	rec, ok := s[from]
	if !ok {
		return Unknown(from, s.Names(), bin)
	}
	if _, clash := s[to]; clash {
		return &UsageError{Msg: fmt.Sprintf("profile %q exists already", to)}
	}
	delete(s, from)
	s[to] = rec
	return nil
}

// Remove deletes name's record. The caller deletes its credentials first.
func (s Set[R]) Remove(name, bin string) error {
	if _, ok := s[name]; !ok {
		return Unknown(name, s.Names(), bin)
	}
	delete(s, name)
	return nil
}

// RenameKeepingCredentials renames a profile whose record embeds Record,
// pointing the new name at the old credential segment, so the keyring items
// are not renamed and macOS asks for no new grant. get and set read and write
// the embedded Record of a record value.
func RenameKeepingCredentials[R any](s Set[R], from, to, bin string, get func(R) Record, set func(*R, Record)) error {
	rec, ok := s[from]
	if !ok {
		return Unknown(from, s.Names(), bin)
	}
	seg := get(rec).CredentialSegment(from)
	if err := s.Rename(from, to, bin); err != nil {
		return err
	}
	moved := s[to]
	r := get(moved)
	if seg != to {
		r.CredentialProfile = seg
	} else {
		r.CredentialProfile = ""
	}
	set(&moved, r)
	s[to] = moved
	return nil
}
