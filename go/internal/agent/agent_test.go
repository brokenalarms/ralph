package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/config"
	"github.com/brokenalarms/ralph/internal/logging"
)

type testLogger struct{}

func (l *testLogger) Emit(_ logging.Opts, _ string, _ ...any)       {}
func (l *testLogger) AgentLog(_ logging.Domain, _ string, _ ...any) {}

// New should create a runner with no CmdFactory — the inner claude.Runner
// uses its default command construction.
func TestNew_NoCmdFactory(t *testing.T) {
	r := New(Config{Logger: &testLogger{}, ProjectDir: "/tmp/project"})

	if r.inner.CmdFactory != nil {
		t.Error("expected CmdFactory to be nil")
	}
}

// New must forward projectDir to both the outer Runner and the inner
// claude.Runner so every spawn path enforces the workDir != projectDir
// invariant.
func TestNew_ForwardsProjectDir(t *testing.T) {
	const projectDir = "/tmp/project"
	r := New(Config{Logger: &testLogger{}, ProjectDir: projectDir})

	if r.ProjectDir != projectDir {
		t.Errorf("Runner.ProjectDir = %q, want %q", r.ProjectDir, projectDir)
	}
	if r.inner.ProjectDir != projectDir {
		t.Errorf("inner.ProjectDir = %q, want %q", r.inner.ProjectDir, projectDir)
	}
}

// Runner must satisfy the interface used by the loop: Run + StopStreaming.
func TestRunner_ImplementsClaudeRunnerInterface(t *testing.T) {
	var r interface {
		Run(claude.RunConfig) (claude.Result, error)
		StopStreaming()
	}
	r = New(Config{Logger: &testLogger{}, ProjectDir: "/tmp/project"})
	_ = r
}

// Run must refuse to spawn an agent when WorkDir is empty. This is the
// structural defense against worktree setup silently failing and the loop
// continuing with an unconfigured cwd.
func TestRun_RefusesEmptyWorkDir(t *testing.T) {
	r := New(Config{Logger: &testLogger{}, ProjectDir: "/tmp/project"})
	_, err := r.Run(claude.RunConfig{WorkDir: ""})
	if err == nil {
		t.Fatal("expected error when WorkDir is empty")
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("error should mention refusal, got: %v", err)
	}
}

// Run must refuse to spawn an agent when WorkDir equals ProjectDir. This
// is the chokepoint that prevents agents from writing into the project
// root when worktree setup has fallen back or been bypassed.
func TestRun_RefusesProjectDirAsWorkDir(t *testing.T) {
	const projectDir = "/tmp/project"
	r := New(Config{Logger: &testLogger{}, ProjectDir: projectDir})
	_, err := r.Run(claude.RunConfig{WorkDir: projectDir})
	if err == nil {
		t.Fatal("expected error when WorkDir == ProjectDir")
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("error should mention refusal, got: %v", err)
	}
}

// Query must refuse to spawn for the same reasons as Run.
func TestQuery_RefusesProjectDirAsWorkDir(t *testing.T) {
	const projectDir = "/tmp/project"
	r := New(Config{Logger: &testLogger{}, ProjectDir: projectDir})
	_, err := r.Query(context.Background(), claude.QueryConfig{WorkDir: projectDir, Prompt: "test"})
	if err == nil {
		t.Fatal("expected error when workDir == projectDir")
	}
}

// Query must refuse to spawn when workDir is empty.
func TestQuery_RefusesEmptyWorkDir(t *testing.T) {
	r := New(Config{Logger: &testLogger{}, ProjectDir: "/tmp/project"})
	_, err := r.Query(context.Background(), claude.QueryConfig{Prompt: "test"})
	if err == nil {
		t.Fatal("expected error when workDir is empty")
	}
}

// Interactive must refuse to spawn an agent at the project root. Catches
// the recurring failure where review or task sessions fell back to the
// main checkout after a worktree setup error.
func TestInteractive_RefusesProjectDirAsWorkDir(t *testing.T) {
	const projectDir = "/tmp/project"
	r := New(Config{Logger: &testLogger{}, ProjectDir: projectDir})
	exitCode, err := r.Interactive(projectDir, "system")
	if err == nil {
		t.Fatal("expected error when workDir == projectDir")
	}
	if exitCode == 0 {
		t.Errorf("exit code should be non-zero on refusal, got %d", exitCode)
	}
}

// Interactive must refuse to spawn when workDir is empty.
func TestInteractive_RefusesEmptyWorkDir(t *testing.T) {
	r := New(Config{Logger: &testLogger{}, ProjectDir: "/tmp/project"})
	_, err := r.Interactive("", "system")
	if err == nil {
		t.Fatal("expected error when workDir is empty")
	}
}

// Runner.stdout() and stderr() must return the custom writer when set,
// falling back to os.Stdout/os.Stderr. This is the mechanism that lets
// Interactive write trailing newlines to the correct destination.
func TestRunner_StdoutStderr_CustomWriters(t *testing.T) {
	var outBuf, errBuf bytes.Buffer
	r := New(Config{Logger: &testLogger{}, ProjectDir: "/tmp/project"})
	r.Stdout = &outBuf
	r.Stderr = &errBuf

	if r.stdout() != &outBuf {
		t.Error("stdout() should return custom writer when Stdout is set")
	}
	if r.stderr() != &errBuf {
		t.Error("stderr() should return custom writer when Stderr is set")
	}
}

// When Stdout/Stderr are not set, the helpers must fall back to the
// os-level file descriptors so Interactive works with the terminal.
func TestRunner_StdoutStderr_Defaults(t *testing.T) {
	r := New(Config{Logger: &testLogger{}, ProjectDir: "/tmp/project"})

	if r.stdout() != os.Stdout {
		t.Error("stdout() should default to os.Stdout")
	}
	if r.stderr() != os.Stderr {
		t.Error("stderr() should default to os.Stderr")
	}
}

// A verifier query's answer is only trusted when the CLI envelope reports a
// successful result carrying structured output; the structured output is
// returned verbatim for the caller to decode against its own schema.
func TestDecodeQueryResult_SuccessReturnsStructuredOutput(t *testing.T) {
	out := []byte(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"verdict":"approve","reason":"all met"}}`)
	got, err := decodeQueryResult(out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(got) != `{"verdict":"approve","reason":"all met"}` {
		t.Errorf("structured output = %s", got)
	}
}

// Every non-success envelope — an error result, a non-success subtype, a
// null or missing structured_output, or output that is not JSON at all —
// must surface as an error so the verifier can never mistake a failed query
// for an answer.
func TestDecodeQueryResult_RejectsUnsuccessfulEnvelopes(t *testing.T) {
	cases := map[string]string{
		"is_error":            `{"type":"result","subtype":"success","is_error":true,"structured_output":{"verdict":"approve","reason":"x"}}`,
		"non-success subtype": `{"type":"result","subtype":"error_max_turns","is_error":false,"structured_output":{"verdict":"approve","reason":"x"}}`,
		"null output":         `{"type":"result","subtype":"success","is_error":false,"structured_output":null}`,
		"missing output":      `{"type":"result","subtype":"success","is_error":false}`,
		"not json":            `API Error: rate limit reached`,
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := decodeQueryResult([]byte(out))
			if err == nil {
				t.Fatalf("expected error, got structured output %s", got)
			}
		})
	}
}

// Proves: with no task_model in config.toml, the model that `ralph task`
// hands the runner makes the claude CLI launch with `--model default`, so the
// session uses the account's default model instead of the last /model pick.
func TestInteractive_DefaultTaskModelLaunchesWithModelDefault(t *testing.T) {
	binDir := t.TempDir()
	argsFile := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	r := New(Config{Logger: &testLogger{}, ProjectDir: t.TempDir()})
	r.Model = config.Defaults().TaskModel
	r.Stdout = &bytes.Buffer{}
	r.Stderr = &bytes.Buffer{}

	if _, err := r.Interactive(t.TempDir(), "system"); err != nil {
		t.Fatalf("Interactive: %v", err)
	}

	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	modelIdx := slices.Index(args, "--model")
	if modelIdx < 0 || modelIdx+1 >= len(args) || args[modelIdx+1] != config.ModelDefault {
		t.Errorf("claude args = %q, want --model %s", args, config.ModelDefault)
	}
}
