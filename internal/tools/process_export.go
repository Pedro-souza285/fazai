package tools

import "context"

// RunProcess runs c with the same reviewed runner that executes run_command: its own process
// group (a Job Object on Windows), killed on cancel and (with ReapGroup) once the command exits, reaped before it returns,
// bounded output, and exactly c.Env as the environment. A non-zero exit is reported in the
// CmdResult, not as an error. It lets other packages (setup checks) run a program without a second
// process supervisor.
func RunProcess(ctx context.Context, c Cmd) (CmdResult, error) {
	return execRunner{}.Run(ctx, c)
}
