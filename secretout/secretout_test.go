package secretout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
)

const value = "distinctive-secret-value"

func deliver(t *testing.T, s Sink) (stdout, stderr, said string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	said, err = s.Deliver(context.Background(), []byte(value), &out, &errOut)
	return out.String(), errOut.String(), said, err
}

func TestMaskShowsPresenceOnly(t *testing.T) {
	if got := Mask(value); got != Redacted {
		t.Fatalf("Mask(value) = %q", got)
	}
	if got := Mask(""); got != "" {
		t.Fatalf("Mask(empty) = %q", got)
	}
}

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		sink Sink
		want error
	}{
		{"nothing asked", Sink{}, nil},
		{"reveal", Sink{Reveal: true}, nil},
		{"command", Sink{Command: "c"}, nil},
		{"new file", Sink{File: filepath.Join(dir, "new")}, nil},
		{"file and command", Sink{File: filepath.Join(dir, "new"), Command: "c"}, ErrManyDestinations},
		{"reveal and file", Sink{Reveal: true, File: filepath.Join(dir, "new")}, ErrManyDestinations},
		{"overwrite without file", Sink{Command: "c", Overwrite: true}, ErrOverwriteWithoutFile},
		{"existing file", Sink{File: existing}, ErrExists},
		{"existing file, overwrite", Sink{File: existing, Overwrite: true}, nil},
		{"directory, overwrite", Sink{File: dir, Overwrite: true}, ErrIsDirectory},
		{"missing parent", Sink{File: filepath.Join(dir, "missing", "new")}, fs.ErrNotExist},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.sink.Check()
			if !errors.Is(err, tc.want) {
				t.Fatalf("Check = %v, want %v", err, tc.want)
			}
		})
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("Check left %d entries, want only the existing file", len(entries))
	}
}

func TestAddFlagsFillsTheSink(t *testing.T) {
	var s Sink
	flags := pflag.NewFlagSet("x", pflag.ContinueOnError)
	AddFlags(flags, &s, "the token")
	if err := flags.Parse([]string{"--to-file", "f", "--overwrite"}); err != nil {
		t.Fatal(err)
	}
	if s.File != "f" || !s.Overwrite || s.Reveal || s.Command != "" {
		t.Fatalf("sink = %+v", s)
	}
	if usage := flags.Lookup("reveal").Usage; !strings.Contains(usage, "the token") {
		t.Fatalf("--reveal help does not name the value: %q", usage)
	}
}

func TestCheckRefusesAnEmptyDestination(t *testing.T) {
	for _, flag := range []string{"--to-file", "--to-command"} {
		var s Sink
		flags := pflag.NewFlagSet("x", pflag.ContinueOnError)
		AddFlags(flags, &s, "the token")
		if err := s.Check(); err != nil {
			t.Fatalf("no flag: %v", err)
		}
		if err := flags.Parse([]string{flag, ""}); err != nil {
			t.Fatal(err)
		}
		if err := s.Check(); !errors.Is(err, ErrEmpty) {
			t.Errorf("%s with an empty value: %v", flag, err)
		}
	}
}

func TestDeliverToFileWritesOwnerOnlyExactBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	stdout, stderr, said, err := deliver(t, Sink{File: path})
	if err != nil {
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
	if !strings.Contains(said, path) {
		t.Fatalf("confirmation %q does not name the file", said)
	}
	assertNoValue(t, stdout+stderr+said)
}

func TestDeliverKeepsAnExistingFileUnlessOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	// createFile directly: a file that appeared after Check.
	if err := createFile(path, []byte(value)); !errors.Is(err, ErrExists) {
		t.Fatalf("err = %v, want ErrExists", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "old" { //nolint:gosec // a path the test made
		t.Fatalf("file now holds %q", got)
	}
	if _, _, _, err := deliver(t, Sink{File: path, Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != value { //nolint:gosec // a path the test made
		t.Fatalf("overwrite left %q", got)
	}
}

func TestDeliverToCommandUsesItsStdin(t *testing.T) {
	got := filepath.Join(t.TempDir(), "got")
	command := `cat > "` + got + `"; echo "a b"; echo note >&2`
	wantOut := "a b\n"
	if runtime.GOOS == "windows" {
		command = `more > "` + got + `" & echo "a b" & echo note >&2`
		wantOut = "\"a b\""
	}
	stdout, stderr, said, err := deliver(t, Sink{Command: command})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(got)       //nolint:gosec // a path the test made
	if runtime.GOOS == "windows" { // more ends its output with a newline
		b = bytes.TrimSpace(b)
	}
	if string(b) != value {
		t.Fatalf("command read %q", b)
	}
	if !strings.Contains(stdout, wantOut) || !strings.Contains(stderr, "note") {
		t.Fatalf("stdout %q, stderr %q", stdout, stderr)
	}
	assertNoValue(t, stdout+stderr+said)
}

func TestDeliverCommandFailureKeepsTheExitStatus(t *testing.T) {
	_, _, said, err := deliver(t, Sink{Command: "exit 7"})
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("err = %v, want exit status 7", err)
	}
	if said != "" {
		t.Fatalf("a failed delivery said %q", said)
	}
	assertNoValue(t, err.Error())
}

func TestDeliverStopsWhenCanceled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := (Sink{Command: "sleep 30; true"}).Deliver(ctx, []byte(value), &bytes.Buffer{}, &bytes.Buffer{})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("returned %v after %v", err, time.Since(start))
	}
}

func TestDeliverDoesNotWaitOnABackgroundChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	start := time.Now()
	if _, _, _, err := deliver(t, Sink{Command: "cat >/dev/null; sleep 30 &"}); err != nil || time.Since(start) > 10*time.Second {
		t.Fatalf("the command took the value, and Deliver said %v after %v", err, time.Since(start))
	}
}

func TestDeliverNeedsAFileOrACommand(t *testing.T) {
	for _, s := range []Sink{{}, {Reveal: true}} {
		if _, _, _, err := deliver(t, s); err == nil {
			t.Errorf("%+v delivered", s)
		}
	}
}

func TestRequireNeedsADestination(t *testing.T) {
	if err := (Sink{}).Require(); !errors.Is(err, ErrNoDestination) {
		t.Fatalf("err = %v", err)
	}
	for _, s := range []Sink{{Reveal: true}, {Command: "c"}, {File: filepath.Join(t.TempDir(), "new")}} {
		if err := s.Require(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

func TestContainsRedactedSeesBothSpellings(t *testing.T) {
	encoded, err := json.Marshal(map[string]string{"token": Mask(value)})
	if err != nil {
		t.Fatal(err)
	}
	for data, want := range map[string]bool{
		string(encoded):             true,
		"token: " + Redacted:        true,
		`{"token":"` + value + `"}`: false,
	} {
		if got := ContainsRedacted([]byte(data)); got != want {
			t.Errorf("ContainsRedacted(%s) = %v", data, got)
		}
	}
}

func assertNoValue(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, value) {
		t.Fatalf("the value is in %q", text)
	}
}
