package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/config"
)

// Runner is the centralized agent module. All agent invocations in Ralph —
// loop iterations, fix agents, verification, review, task manager — go
// through this type. It wraps the underlying CLI and provides the foundation
// for agent-agnosticism: swapping Claude for another agent becomes a
// configuration change, not a refactor.
// Re-export model constants from config for convenience.
const (
	ModelSonnet = config.ModelSonnet
	ModelOpus   = config.ModelOpus
	ModelFable  = config.ModelFable
)

type Runner struct {
	Logger claude.Log
	Model  string
	// MaxBudgetUSD caps the spend of print-mode runs; 0 means no cap.
	MaxBudgetUSD  float64
	FallbackModel string
	// ProjectDir is the repository root that agents must NEVER chdir into.
	// All agent spawn paths (Run, Query, Interactive) reject workDir values
	// that are empty or equal to ProjectDir. This is the chokepoint that
	// enforces the worktree invariant — see the worktree-invariant docs in
	// internal/git for the architectural rationale.
	ProjectDir string
	Stdout     io.Writer
	Stderr     io.Writer
	inner      *claude.Runner
}

// Config holds the settings shared by every agent a Runner spawns.
type Config struct {
	Logger claude.Log
	// ProjectDir is the repository root. It is stored so every agent spawn can
	// verify cmd.Dir != projectDir before exec — preventing the "worktree leaked
	// into main" failure mode where a misconfigured workDir causes agents to
	// write into the main checkout.
	ProjectDir    string
	MaxBudgetUSD  float64
	FallbackModel string
}

// New creates a Runner that delegates to the underlying CLI.
func New(cfg Config) *Runner {
	return &Runner{
		Logger:        cfg.Logger,
		ProjectDir:    cfg.ProjectDir,
		MaxBudgetUSD:  cfg.MaxBudgetUSD,
		FallbackModel: cfg.FallbackModel,
		inner: &claude.Runner{
			Logger:     cfg.Logger,
			ProjectDir: cfg.ProjectDir,
		},
	}
}

// checkWorkDir enforces the worktree invariant: agents must run in a
// worktree, never in the project root and never with an empty cwd.
// Called from Run, Query, and Interactive — every code path that spawns
// an agent process.
func (r *Runner) checkWorkDir(workDir string) error {
	if workDir == "" {
		return fmt.Errorf("agent spawn refused: workDir is empty (worktree setup must have failed)")
	}
	if r.ProjectDir != "" && workDir == r.ProjectDir {
		return fmt.Errorf("agent spawn refused: workDir == projectDir (%s) — worktree setup must have failed", workDir)
	}
	return nil
}

// Run spawns a non-interactive agent process. This is the single code path
// for iteration agents, fix agents, and any other long-running invocation
// that ends with a structured completion.
func (r *Runner) Run(cfg claude.RunConfig) (claude.Result, error) {
	if err := r.checkWorkDir(cfg.WorkDir); err != nil {
		return claude.Result{}, err
	}
	cfg.MaxBudgetUSD = r.MaxBudgetUSD
	cfg.FallbackModel = r.FallbackModel
	return r.inner.Run(cfg)
}

// StopStreaming stops active streaming goroutines from a previous Run.
func (r *Runner) StopStreaming() {
	r.inner.StopStreaming()
}

// InjectMessage writes a user message to the running agent's stdin pipe.
func (r *Runner) InjectMessage(msg string) error {
	return r.inner.InjectMessage(msg)
}

// Query runs a quick non-interactive agent for verification (LLM review)
// and returns its structured output, which the CLI validates against
// cfg.Schema. This is the single code path for all prompt-response style
// invocations (no signal polling, no streaming). Any failure — the command
// erroring, an undecodable envelope, or a result without structured
// output — is returned as an error, never as an answer.
func (r *Runner) Query(ctx context.Context, cfg claude.QueryConfig) (json.RawMessage, error) {
	if err := r.checkWorkDir(cfg.WorkDir); err != nil {
		return nil, err
	}
	// Hermetic context: the LLM verifier is a code agent — load only
	// repo-committed project settings/CLAUDE.md, never user-global config,
	// and run no hooks.
	args := []string{"--print", "--setting-sources", "project", "--settings", claude.DisableAllHooksSettings, "--output-format", "json", "--json-schema", cfg.Schema}
	if cfg.Model != "" {
		args = append(args, "--model", cfg.Model)
	}
	args = append(args, claude.SpendArgs(r.MaxBudgetUSD, r.FallbackModel)...)
	if len(cfg.AllowedTools) > 0 {
		args = append(args, "--allowedTools", strings.Join(cfg.AllowedTools, ","))
	}
	args = append(args, "-p", cfg.Prompt)

	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = cfg.WorkDir
	// Disable Claude's machine-local auto-memory for reproducible verification,
	// and auto-compaction so the LLM verifier uses the model's full context
	// window instead of being silently summarized.
	cmd.Env = append(os.Environ(), "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "DISABLE_AUTO_COMPACT=1")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("claude query failed: %w", err)
	}
	return decodeQueryResult(out)
}

type queryEnvelope struct {
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

// decodeQueryResult extracts structured_output from a print-mode JSON
// result envelope, rejecting any envelope that does not report success.
func decodeQueryResult(out []byte) (json.RawMessage, error) {
	var env queryEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, fmt.Errorf("claude query result did not decode: %w", err)
	}
	if env.IsError {
		return nil, fmt.Errorf("claude query reported an error (subtype %q)", env.Subtype)
	}
	if env.Subtype != "success" {
		return nil, fmt.Errorf("claude query did not succeed (subtype %q)", env.Subtype)
	}
	if len(env.StructuredOutput) == 0 || string(env.StructuredOutput) == "null" {
		return nil, fmt.Errorf("claude query returned no structured output")
	}
	return env.StructuredOutput, nil
}

// Interactive runs an interactive agent session (review, task manager).
// Returns the exit code. This is the single code path for all interactive
// agent invocations that connect stdin/stdout to the terminal.
//
// After the subprocess exits, a trailing newline is written to stdout and
// stderr. This prevents the caller's subsequent log output from being
// interleaved with the CLI's exit message (e.g. "Resume this session…").
func (r *Runner) Interactive(workDir, systemPrompt string, extraArgs ...string) (int, error) {
	if err := r.checkWorkDir(workDir); err != nil {
		return 1, err
	}
	args := []string{"--permission-mode", "bypassPermissions", "--system-prompt", systemPrompt}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	args = append(args, claude.SpendArgs(0, r.FallbackModel)...)
	args = append(args, extraArgs...)

	stdout := r.stdout()
	stderr := r.stderr()

	cmd := exec.Command("claude", args...)
	cmd.Dir = workDir
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	exitCode := 0
	if err := cmd.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return 1, err
		}
	}

	fmt.Fprintln(stdout)
	fmt.Fprintln(stderr)

	return exitCode, nil
}

func (r *Runner) stdout() io.Writer {
	if r.Stdout != nil {
		return r.Stdout
	}
	return os.Stdout
}

func (r *Runner) stderr() io.Writer {
	if r.Stderr != nil {
		return r.Stderr
	}
	return os.Stderr
}
