//go:build darwin && cgo

package credstore

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/byteness/keyring"
)

// Use the same executable for both processes. Keychain grants belong to the
// executable, not a Store or a process. The explicit path isolates all calls
// from the user's keychain search list.
func TestNativeKeychainRotation(t *testing.T) {
	const childPath = "CREDSTORE_TEST_ROTATION_KEYCHAIN"
	const service = "credstore-rotation-probe"
	const account = "work/oauth_token"
	base := filepath.Join(t.TempDir(), "rotation")
	childBase := os.Getenv(childPath)
	child := childBase != ""
	if !child {
		newThrowawayKeychain(t, base+".keychain")
		runSecurityTool(t, "unlock-keychain", "-p", "probe", base+".keychain")
	}
	cfg, err := buildKeyringConfig(BackendKeychain, service, &Options{KeychainNativeReads: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	kcfg := keyringConfigFromBackendConfig(cfg)
	kcfg.KeychainName = base // ByteNess appends ".keychain".
	if child {
		kcfg.KeychainName = childBase
	}
	kr, err := keyring.Open(kcfg)
	if err != nil {
		t.Fatal(err)
	}
	be := keychainBackend(bytenessBackend{kr: kr}, cfg)
	if _, ok := be.(keychainNativeReadBackend); !ok {
		t.Fatal("rotating store must use the native reader")
	}
	const rotated = "synthetic\x00rotated\n"
	if child {
		item, err := be.get(account)
		if err != nil || string(item.data) != rotated {
			t.Fatalf("fresh-process read of rotated token failed: %v", err)
		}
		return
	}
	for _, value := range []string{"initial", rotated} {
		if err := be.set(keyringItemForWrite(service, account, []byte(value))); err != nil {
			t.Fatal(err)
		}
	}
	// Temporary keychains outside ~/Library/Keychains can omit partition
	// enforcement altogether. Don't mistake that for coverage of #86.
	// #nosec G204 -- metadata only, scoped to this test's disposable keychain.
	acl, err := exec.Command("/usr/bin/security", "dump-keychain", "-a", base+".keychain").Output()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(acl, []byte("partition_id")) {
		if !bytes.Contains(acl, []byte("description: cdhash:")) || bytes.Contains(acl, []byte("apple-tool:")) {
			t.Fatal("expected only the native writer's partition after rotation")
		}
		t.Log("partitioned keychain: native writer only")
	} else {
		t.Log("unpartitioned keychain: testing fresh-process read only")
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// #nosec G204 -- re-execute this test binary with a fixed test name.
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestNativeKeychainRotation$")
	cmd.Env = append(os.Environ(), childPath+"="+base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fresh process: %v\n%s", err, out)
	}
}
