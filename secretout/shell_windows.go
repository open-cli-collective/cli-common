package secretout

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand sets the command line itself: cmd.exe does not undo the quoting
// os/exec applies to arguments, so a quote in command would reach it escaped.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /S /C "` + command + `"`}
	return cmd
}
