// Package secretout is how a CLI hands its caller a secret value it read or
// minted: it masks the value in output, prints it only when the caller passes
// --reveal, and delivers it to a file or to a command's stdin without printing
// it. The rule it implements is docs/working-with-secrets.md §1.13.
//
// There is no terminal check: an agent transcript and a CI log look the same as
// a pipe into a secret store, so the caller names the destination.
package secretout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/pflag"
)

// Redacted stands in for a secret value wherever one is shown, in text and JSON.
const Redacted = "<redacted>"

// Mask returns Redacted for a value that is present and "" for one that is not,
// so output still says whether there is a value.
func Mask(value string) string {
	if value == "" {
		return ""
	}
	return Redacted
}

// ContainsRedacted reports whether data holds Redacted, as text or as Go's JSON
// encoder escapes it. A command that writes a payload another command printed
// refuses one that does: the masked copy would replace the live value.
func ContainsRedacted(data []byte) bool {
	return bytes.Contains(data, []byte(Redacted)) || bytes.Contains(data, []byte(`\u003credacted\u003e`))
}

// The ways a caller can name a destination wrongly, all usage errors.
var (
	ErrNoDestination        = errors.New("no destination for the secret; pass one of --to-file, --to-command and --reveal")
	ErrManyDestinations     = errors.New("pass only one of --to-file, --to-command and --reveal")
	ErrOverwriteWithoutFile = errors.New("--overwrite goes with --to-file")
	ErrExists               = errors.New("file exists; pass --overwrite to replace it")
	ErrEmpty                = errors.New("--to-file and --to-command need a value")
	ErrIsDirectory          = errors.New("--to-file names a directory")
)

// Sink is where the caller asked a secret value to go. The zero Sink means the
// caller did not ask for the value, so the command shows Redacted.
type Sink struct {
	Reveal    bool
	File      string
	Overwrite bool
	// Command is a shell command line.
	Command string

	flags *pflag.FlagSet
}

// AddFlags registers --reveal, --to-file, --overwrite and --to-command.
// what names the value in their help, such as "the access token".
func AddFlags(fs *pflag.FlagSet, s *Sink, what string) {
	s.flags = fs
	fs.BoolVar(&s.Reveal, "reveal", false, "Print "+what+"; it stays in terminal history, CI logs and agent transcripts")
	fs.StringVar(&s.File, "to-file", "", "Write "+what+" to this path, created with mode 0600, without printing it")
	fs.BoolVar(&s.Overwrite, "overwrite", false, "Let --to-file replace an existing file")
	fs.StringVar(&s.Command, "to-command", "", "Run this shell command with "+what+" on its stdin, without printing it")
}

// Delivers reports whether the caller named a file or a command.
func (s Sink) Delivers() bool { return s.File != "" || s.Command != "" }

// Check reports a destination that cannot take the value. A command calls it
// before it reads or mints the secret, so a mistake loses no value.
func (s Sink) Check() error {
	named := 0
	for _, asked := range []bool{s.Reveal, s.File != "", s.Command != ""} {
		if asked {
			named++
		}
	}
	switch {
	case s.given("to-file") && s.File == "", s.given("to-command") && s.Command == "":
		return ErrEmpty
	case named > 1:
		return ErrManyDestinations
	case s.Overwrite && s.File == "":
		return ErrOverwriteWithoutFile
	case s.File != "":
		return checkFile(s.File, s.Overwrite)
	}
	return nil
}

// Require is Check for a command whose value cannot be read again, such as one
// that mints a key: naming no destination is an error too.
func (s Sink) Require() error {
	if !s.Reveal && !s.Delivers() {
		return ErrNoDestination
	}
	return s.Check()
}

// given reports whether the caller passed the flag. An unset shell variable
// passes it with an empty value, which must not read as no destination: the
// command would mask the value and succeed.
func (s Sink) given(flag string) bool { return s.flags != nil && s.flags.Changed(flag) }

func checkFile(path string, overwrite bool) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.IsDir():
		return fmt.Errorf("%s: %w", path, ErrIsDirectory)
	case err == nil && !overwrite:
		return fmt.Errorf("%s: %w", path, ErrExists)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}
	probe, err := os.CreateTemp(filepath.Dir(path), ".secretout-*")
	if err != nil {
		return fmt.Errorf("--to-file cannot be written: %w", err)
	}
	_ = probe.Close()
	return os.Remove(probe.Name())
}

// Deliver writes the value, byte for byte, to the file or the command's stdin
// the caller named, and returns a line saying where it went. The command's own
// output goes to stdout and stderr. It is for a Sink that Delivers: the command
// itself prints a revealed or masked value.
func (s Sink) Deliver(ctx context.Context, value []byte, stdout, stderr io.Writer) (string, error) {
	if err := s.Check(); err != nil {
		return "", err
	}
	switch {
	case s.Command != "":
		if err := runCommand(ctx, s.Command, value, stdout, stderr); err != nil {
			return "", err
		}
		return "sent it to the --to-command command", nil
	case s.File != "":
		write := createFile
		if s.Overwrite {
			write = replaceFile
		}
		if err := write(s.File, value); err != nil {
			return "", err
		}
		return "wrote it to " + s.File, nil
	}
	return "", errors.New("no file or command to deliver the secret to")
}

// replaceFile moves a finished 0600 file into place, so a failure keeps the old
// file and no reader sees part of the value.
func replaceFile(path string, value []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(value)
	if err := errors.Join(err, tmp.Chmod(0o600), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// createFile fails when path exists, so a file made since Check stays.
func createFile(path string, value []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the path the caller named
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s: %w", path, ErrExists)
	}
	if err != nil {
		return err
	}
	_, err = f.Write(value)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
	}
	return err
}

func runCommand(ctx context.Context, command string, value []byte, stdout, stderr io.Writer) error {
	cmd := shellCommand(ctx, command)
	// Canceling kills the shell; a child of it can still hold the output open.
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(value)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("the --to-command command was stopped: %w", ctx.Err())
	case errors.Is(err, exec.ErrWaitDelay):
		return nil // The command succeeded; something it left running holds the output.
	}
	return fmt.Errorf("the --to-command command failed: %w", err)
}
