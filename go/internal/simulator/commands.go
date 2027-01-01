package simulator

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
)

// commands is the process boundary of the simulator module: the two Apple and
// Meta command-line tools that control a simulator, and the project's own
// build command. Production uses execCommands; tests inject a stateful double.
type commands interface {
	// LookPath reports whether tool is installed.
	LookPath(tool string) error
	Xcrun(ctx context.Context, args ...string) ([]byte, error)
	Idb(ctx context.Context, args ...string) ([]byte, error)
	// StopCompanion ends the background idb_companion process serving the
	// simulator, if there is one.
	StopCompanion(ctx context.Context, udid string) error
	// Shell runs the project's build command in dir and returns everything it
	// printed.
	Shell(ctx context.Context, dir, command string) ([]byte, error)
}

type execCommands struct{}

func (execCommands) LookPath(tool string) error {
	_, err := exec.LookPath(tool)
	return err
}

func (execCommands) Xcrun(ctx context.Context, args ...string) ([]byte, error) {
	return output(exec.CommandContext(ctx, "xcrun", args...))
}

func (execCommands) Idb(ctx context.Context, args ...string) ([]byte, error) {
	return output(exec.CommandContext(ctx, "idb", args...))
}

// pkill exits 1 when no process matched, which here means there was no
// companion to stop.
const pkillNoMatch = 1

func (execCommands) StopCompanion(ctx context.Context, udid string) error {
	err := exec.CommandContext(ctx, "pkill", "-f", "idb_companion --udid "+udid).Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == pkillNoMatch {
		return nil
	}
	return err
}

func (execCommands) Shell(ctx context.Context, dir, command string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}

// output runs cmd and returns its stdout. A failure carries the tool's own
// stderr, which is where simctl and idb say what went wrong.
func output(cmd *exec.Cmd) ([]byte, error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, &CommandError{
			Command: strings.Join(cmd.Args, " "),
			Stderr:  strings.TrimSpace(stderr.String()),
			Err:     err,
		}
	}
	return out, nil
}

// CommandError is a failed simctl or idb invocation.
type CommandError struct {
	Command string
	Stderr  string
	Err     error
}

func (e *CommandError) Error() string {
	if e.Stderr == "" {
		return e.Command + ": " + e.Err.Error()
	}
	return e.Command + ": " + e.Stderr
}

func (e *CommandError) Unwrap() error { return e.Err }

// ToolMissingError is returned when a required command-line tool is not
// installed.
type ToolMissingError struct {
	Tool string
}

func (e *ToolMissingError) Error() string {
	return e.Tool + " is not installed or not on PATH"
}

// ErrNoSimulator is returned when a command needs the loop's simulator and the
// environment names none.
var ErrNoSimulator = errors.New("no simulator: " + EnvUDID + " is not set")
