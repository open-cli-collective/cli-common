package profile

import (
	"fmt"
	"sort"
)

// Record is what the profile package keeps in a CLI's per-profile config
// entry. A CLI embeds it (`yaml:",inline"`) in its own profile struct, which
// then satisfies Entry through the promoted Credential method.
//
// CredentialProfile is forward-only: a release that predates it reads a
// renamed profile's credentials under the profile's new name and reports it
// signed out (or, with strict YAML, fails to load). A CLI that adopts Record
// says so in its CHANGELOG; downgrading past it means renaming the profile
// back to its credential segment first (`profiles rename <name> <segment>`
// clears the field).
type Record struct {
	// CredentialProfile is the credstore profile segment holding this
	// profile's credentials when it differs from the profile's name: set by
	// a rename, so the keychain items keep their names and their grants.
	CredentialProfile string `yaml:"credential_profile,omitempty" json:"credential_profile,omitempty"`
}

// Credential returns r itself; a struct embedding Record gets it promoted,
// which is how Set reaches the record inside a CLI's own type.
func (r *Record) Credential() *Record { return r }

// CredentialSegment is the credstore profile segment for profile name.
func (r Record) CredentialSegment(name string) string {
	if r.CredentialProfile != "" {
		return r.CredentialProfile
	}
	return name
}

// Entry is the constraint on a Set's record type R: *R has Credential,
// which any struct embedding Record has.
type Entry[R any] interface {
	*R
	Credential() *Record
}

// Set is the configured profiles, name to the CLI's record type, with the
// invariant that no two profiles share a credential segment: one account's
// sign-in can never reach or remove another's. A CLI's config holds
// `map[string]MyProfile`; convert with Set[MyProfile, *MyProfile](m).
type Set[R any, P Entry[R]] map[string]R

func (s Set[R, P]) segment(name string) string {
	r := s[name]
	return P(&r).Credential().CredentialSegment(name)
}

// Names returns the configured names, sorted.
func (s Set[R, P]) Names() []string {
	out := make([]string, 0, len(s))
	for n := range s {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Segment is the credstore profile segment of a configured profile: the
// one to open, sign in under and delete. Unknown is a usage error.
func (s Set[R, P]) Segment(name, bin string) (string, error) {
	if _, ok := s[name]; !ok {
		return "", Unknown(name, s.Names(), bin)
	}
	return s.segment(name), nil
}

// holder returns the profile other than except whose credentials live
// under segment seg, if any.
func (s Set[R, P]) holder(seg, except string) (string, bool) {
	for n := range s {
		if n != except && s.segment(n) == seg {
			return n, true
		}
	}
	return "", false
}

// Add records name with a zero record. Refused when the name exists or when
// another profile's credentials live under that segment (it was renamed
// away from this name), since the new profile's sign-in would land on them.
func (s Set[R, P]) Add(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if _, ok := s[name]; ok {
		return &UsageError{Msg: fmt.Sprintf("profile %q exists already", name)}
	}
	if other, ok := s.holder(name, ""); ok {
		return &UsageError{
			Msg: fmt.Sprintf("profile %q keeps its credentials under %q (it was renamed from it); "+
				"pick another name", other, name),
		}
	}
	var zero R
	s[name] = zero
	return nil
}

// Rename renames from to to. The credentials stay under their segment:
// the moved record points at it, so no keyring item is renamed and macOS
// asks for no new grant (renaming back to the segment clears the pointer).
// Refused when to exists or holds another profile's credentials.
func (s Set[R, P]) Rename(from, to, bin string) error {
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
	if other, ok := s.holder(to, from); ok {
		return &UsageError{
			Msg: fmt.Sprintf("profile %q keeps its credentials under %q; pick another name", other, to),
		}
	}
	seg := s.segment(from)
	cred := P(&rec).Credential()
	if seg == to {
		cred.CredentialProfile = ""
	} else {
		cred.CredentialProfile = seg
	}
	delete(s, from)
	s[to] = rec
	return nil
}

// Remove deletes name's record and returns the credential segment its
// credentials live under, which the caller deletes (before saving the
// config, so a failure leaves the profile listed). Unknown is a usage error.
func (s Set[R, P]) Remove(name, bin string) (string, error) {
	seg, err := s.Segment(name, bin)
	if err != nil {
		return "", err
	}
	delete(s, name)
	return seg, nil
}
