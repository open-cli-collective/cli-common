// Package secretout is how a CLI handles a secret value it reads or mints: it
// masks the value in output, prints it only when the caller passes --reveal,
// and delivers it to a file or to a command's stdin without printing it. The
// rule it implements is docs/working-with-secrets.md §1.13.
//
// There is no terminal check: an agent transcript and a CI log look the same as
// a pipe into a secret store, so the caller names the destination.
package secretout

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// The ways a caller can name a destination wrongly. Each is a usage error.
var (
	ErrNoDestination        = errors.New("no destination for the secret; pass one of --to-file, --to-command or --reveal")
	ErrManyDestinations     = errors.New("pass only one of --to-file, --to-command and --reveal")
	ErrOverwriteWithoutFile = errors.New("--overwrite goes with --to-file")
	ErrExists               = errors.New("file exists; pass --overwrite to replace it")
)

// Sink is where the caller asked a secret value to go. The zero Sink means the
// caller did not ask for the value, so the command shows Redacted.
type Sink struct {
	Reveal    bool
	File      string
	Overwrite bool
	// Command is a shell command line.
	Command string
}

// FlagSet is the part of a flag set AddFlags needs. Both pflag's (a cobra
// command's Flags()) and the standard library's have it.
type FlagSet interface {
	BoolVar(p *bool, name string, value bool, usage string)
	StringVar(p *string, name string, value string, usage string)
}

// AddFlags registers --reveal, --to-file, --overwrite and --to-command on fs.
// what names the value in their help, such as "the access token".
func AddFlags(fs FlagSet, s *Sink, what string) {
	fs.BoolVar(&s.Reveal, "reveal", false, "Print "+what+"; it stays in terminal history, CI logs and agent transcripts")
	fs.StringVar(&s.File, "to-file", "", "Write "+what+" to this path, created with mode 0600, without printing it")
	fs.BoolVar(&s.Overwrite, "overwrite", false, "Let --to-file replace an existing file")
	fs.StringVar(&s.Command, "to-command", "", "Run this shell command with "+what+" on its stdin, without printing it")
}

// Delivers reports whether the caller named a file or a command.
func (s Sink) Delivers() bool { return s.File != "" || s.Command != "" }

// Check reports a destination the caller named wrongly. A command calls it
// before it reads or mints the secret, so a mistake costs no upstream call and
// loses no value.
func (s Sink) Check() error {
	named := 0
	for _, asked := range []bool{s.Reveal, s.File != "", s.Command != ""} {
		if asked {
			named++
		}
	}
	switch {
	case named > 1:
		return ErrManyDestinations
	case s.Overwrite && s.File == "":
		return ErrOverwriteWithoutFile
	}
	if s.File != "" && !s.Overwrite {
		if _, err := os.Lstat(s.File); err == nil {
			return fmt.Errorf("%s: %w", s.File, ErrExists)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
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

// Deliver writes the value, byte for byte, to the file or the command's stdin
// the caller named. The command's own output goes to stdout and stderr.
func (s Sink) Deliver(value []byte, stdout, stderr io.Writer) error {
	if !s.Delivers() {
		return ErrNoDestination
	}
	if err := s.Check(); err != nil {
		return err
	}
	if s.File != "" {
		return writeFile(s.File, value, s.Overwrite)
	}
	return runCommand(s.Command, value, stdout, stderr)
}

// Describe says where Deliver put the value, for a confirmation line.
func (s Sink) Describe() string {
	if s.File != "" {
		return "wrote it to " + s.File
	}
	return "sent it to the --to-command command"
}

// writeFile moves a finished 0600 file into place, so no reader sees part of
// the value and a failure leaves no file. Without overwrite the move is a hard
// link, which fails when path exists, so a file created after Check stays.
func writeFile(path string, value []byte, overwrite bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := fill(tmp, value); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if overwrite {
		return os.Rename(tmp.Name(), path)
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s: %w", path, ErrExists)
		}
		return err
	}
	return nil
}

func fill(f *os.File, value []byte) error {
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(value); err != nil {
		return err
	}
	return f.Sync()
}

func runCommand(command string, value []byte, stdout, stderr io.Writer) error {
	shell, flag := "sh", "-c"
	if runtime.GOOS == "windows" {
		shell, flag = "cmd", "/C"
	}
	cmd := exec.Command(shell, flag, command) //nolint:gosec // running the caller's own command is the purpose of --to-command
	cmd.Stdin = bytes.NewReader(value)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("the --to-command command exited with status %d", exit.ExitCode())
		}
		return fmt.Errorf("the --to-command command could not run: %w", err)
	}
	return nil
}
