package secretout

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const value = "distinctive-secret-value"

func TestMaskShowsPresenceOnly(t *testing.T) {
	if got := Mask(value); got != Redacted {
		t.Fatalf("Mask(value) = %q", got)
	}
	if got := Mask(""); got != "" {
		t.Fatalf("Mask(empty) = %q", got)
	}
}

func TestCheck(t *testing.T) {
	existing := filepath.Join(t.TempDir(), "existing")
	if err := os.WriteFile(existing, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		sink    Sink
		check   error
		require error
	}{
		{"nothing asked", Sink{}, nil, ErrNoDestination},
		{"reveal", Sink{Reveal: true}, nil, nil},
		{"command", Sink{Command: "c"}, nil, nil},
		{"new file", Sink{File: existing + ".new"}, nil, nil},
		{"file and command", Sink{File: "f", Command: "c"}, ErrManyDestinations, ErrManyDestinations},
		{"reveal and file", Sink{Reveal: true, File: "f"}, ErrManyDestinations, ErrManyDestinations},
		{"overwrite without file", Sink{Command: "c", Overwrite: true}, ErrOverwriteWithoutFile, ErrOverwriteWithoutFile},
		{"existing file", Sink{File: existing}, ErrExists, ErrExists},
		{"existing file, overwrite", Sink{File: existing, Overwrite: true}, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.sink.Check(); !errors.Is(err, tc.check) {
				t.Errorf("Check = %v, want %v", err, tc.check)
			}
			if err := tc.sink.Require(); !errors.Is(err, tc.require) {
				t.Errorf("Require = %v, want %v", err, tc.require)
			}
		})
	}
}

func TestAddFlagsFillsTheSink(t *testing.T) {
	var s Sink
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	AddFlags(fs, &s, "the token")
	if err := fs.Parse([]string{"--to-file", "f", "--overwrite"}); err != nil {
		t.Fatal(err)
	}
	if want := (Sink{File: "f", Overwrite: true}); s != want {
		t.Fatalf("sink = %+v, want %+v", s, want)
	}
	if usage := fs.Lookup("reveal").Usage; !strings.Contains(usage, "the token") {
		t.Fatalf("--reveal help does not name the value: %q", usage)
	}
}

func TestDeliverToFileWritesOwnerOnlyExactBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	var out, errOut bytes.Buffer
	if err := (Sink{File: path}).Deliver([]byte(value), &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != value { //nolint:gosec // a path the test made
		t.Fatalf("file holds %q, err %v", got, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v, err %v", info.Mode().Perm(), err)
		}
	}
	assertNoValue(t, out.String()+errOut.String())
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("left %d entries in the directory, want only the file", len(entries))
	}
}

func TestDeliverKeepsAnExistingFileUnlessOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	// writeFile directly: a file that appeared after Check.
	if err := writeFile(path, []byte(value), false); !errors.Is(err, ErrExists) {
		t.Fatalf("err = %v, want ErrExists", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "old" { //nolint:gosec // a path the test made
		t.Fatalf("file now holds %q", got)
	}
	if err := (Sink{File: path, Overwrite: true}).Deliver([]byte(value), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != value { //nolint:gosec // a path the test made
		t.Fatalf("overwrite left %q", got)
	}
}

func TestDeliverToCommandUsesItsStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	got := filepath.Join(t.TempDir(), "got")
	var out, errOut bytes.Buffer
	if err := (Sink{Command: "cat > '" + got + "'; echo stored; echo note >&2"}).Deliver([]byte(value), &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(got); string(b) != value { //nolint:gosec // a path the test made
		t.Fatalf("command read %q", b)
	}
	if out.String() != "stored\n" || errOut.String() != "note\n" {
		t.Fatalf("stdout %q, stderr %q", out.String(), errOut.String())
	}
}

func TestDeliverCommandFailureNamesTheStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	err := (Sink{Command: "cat >/dev/null; exit 7"}).Deliver([]byte(value), &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "status 7") {
		t.Fatalf("err = %v, want the exit status", err)
	}
	assertNoValue(t, err.Error())
}

func TestDeliverWithoutADestinationFails(t *testing.T) {
	if err := (Sink{Reveal: true}).Deliver([]byte(value), &bytes.Buffer{}, &bytes.Buffer{}); !errors.Is(err, ErrNoDestination) {
		t.Fatalf("err = %v", err)
	}
}

func TestScrubErrorRemovesValuesAndKeepsTheChain(t *testing.T) {
	const odd = `p"w&d=1 2`
	err := fmt.Errorf("fill(%q) as fill(\"%s\") then GET https://h/?t=%s&u=%s: %w", odd, odd, url.QueryEscape(odd), value, fs.ErrPermission)
	got := ScrubError(err, "", odd, value)
	for _, leaked := range []string{odd, `p\"w`, url.QueryEscape(odd), value} {
		if strings.Contains(got.Error(), leaked) {
			t.Errorf("%q still in %q", leaked, got)
		}
	}
	if !errors.Is(got, fs.ErrPermission) {
		t.Error("the wrapped error is lost")
	}
}

func TestScrubErrorLeavesOtherErrorsAlone(t *testing.T) {
	err := errors.New("timeout")
	if got := ScrubError(err, value); got != err { //nolint:errorlint // the same error, not one that wraps it
		t.Fatalf("got %v", got)
	}
	if ScrubError(nil, value) != nil {
		t.Fatal("nil became an error")
	}
}

func assertNoValue(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, value) {
		t.Fatalf("the value is in %q", text)
	}
}
