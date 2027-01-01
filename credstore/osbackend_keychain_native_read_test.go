//go:build cgo || windows

package credstore

import (
	"errors"
	"strings"
	"testing"

	"github.com/byteness/keyring"
)

// A refused read is scripted the way ByteNess reports it on macOS: Get says
// not found while GetMetadata still finds the item.
func TestNativeKeychainGetTellsRefusedFromMissing(t *testing.T) {
	stored := keyring.Metadata{Item: &keyring.Item{Key: "default/token"}}
	boom := errors.New("boom")
	for _, tc := range []struct {
		name string
		kr   captureBytenessKeyring
		want error
	}{
		{"refused", captureBytenessKeyring{getErr: keyring.ErrKeyNotFound, metadataRet: stored}, ErrAccessDenied},
		{"missing", captureBytenessKeyring{getErr: keyring.ErrKeyNotFound, metadataErr: keyring.ErrKeyNotFound}, ErrNotFound},
		{"metadata failure", captureBytenessKeyring{getErr: keyring.ErrKeyNotFound, metadataErr: boom}, boom},
		{"read failure", captureBytenessKeyring{getErr: boom, metadataRet: stored}, boom},
		{"present but empty", captureBytenessKeyring{getRet: keyring.Item{Key: "default/token"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := nativeKeychainStore(&tc.kr)
			value, err := b.get("default/token")
			if value != "" || !errors.Is(err, tc.want) {
				t.Fatalf("get = %q, %v; want empty value and %v", value, err, tc.want)
			}
			for _, other := range []error{ErrAccessDenied, ErrNotFound} {
				if !errors.Is(tc.want, other) && errors.Is(err, other) {
					t.Fatalf("get error = %v, must not match %v", err, other)
				}
			}
			if errors.Is(tc.want, ErrAccessDenied) && !strings.Contains(err.Error(), "allow the macOS Keychain prompt") {
				t.Fatalf("refused read does not say what to do: %v", err)
			}
		})
	}
}

// A refused pre-check must not look like an absent credential, or Set would
// replace a stored value without WithOverwrite.
func TestNativeKeychainSetKeepsRefusedCredential(t *testing.T) {
	kr := &captureBytenessKeyring{
		getErr:      keyring.ErrKeyNotFound,
		metadataRet: keyring.Metadata{Item: &keyring.Item{Key: "default/token"}},
	}
	err := nativeKeychainStore(kr).set("default/token", "new", false)
	if !errors.Is(err, ErrAccessDenied) || kr.setCalls != 0 {
		t.Fatalf("set = %v with %d writes, want %v and none", err, kr.setCalls, ErrAccessDenied)
	}
}

func nativeKeychainStore(kr keyring.Keyring) *osKeyringBackend {
	cfg := backendConfig{keychainNativeReads: true}
	return &osKeyringBackend{kr: keychainBackend(bytenessBackend{kr: kr}, cfg), backendKind: BackendKeychain, service: "svc"}
}
