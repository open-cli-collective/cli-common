//go:build cgo || windows

package credstore

import (
	"errors"
	"fmt"
)

// errKeychainAccessDenied adds the macOS remedy to ErrAccessDenied.
var errKeychainAccessDenied = fmt.Errorf("%w; rerun and allow the macOS Keychain prompt", ErrAccessDenied)

// keychainNativeReadBackend corrects the native reader's "not found". ByteNess
// reports every failed Keychain query that way, including one the user refused,
// and drops the underlying status. Item metadata is readable without the item's
// access grant, so it shows whether the credential is really absent.
type keychainNativeReadBackend struct {
	keyringBackend
}

func (b keychainNativeReadBackend) get(itemKey string) (keyringItem, error) {
	item, err := b.keyringBackend.get(itemKey)
	if !errors.Is(err, errKeyringItemNotFound) {
		return item, err
	}
	if _, err := b.metadata(itemKey); err != nil {
		return keyringItem{}, err
	}
	return keyringItem{}, errKeychainAccessDenied
}
