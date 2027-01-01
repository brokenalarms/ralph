package claude

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/brokenalarms/ralph/internal/logging"
)

// agentArgs is the claude command line for one agent run.
func agentArgs(cfg RunConfig) []string {
	args := []string{
		"--print", "--verbose",
		"--output-format", "stream-json",
		"--permission-mode", "bypassPermissions",
		// Hermetic context: load only repo-committed project settings/CLAUDE.md,
		// never the user-global ~/.claude config. Combined with the
		// CLAUDE_CODE_DISABLE_AUTO_MEMORY env in buildAgentEnv, the agent sees
		// only the orchestrator's prompt + project repo context.
		"--setting-sources", "project",
		"--settings", DisableAllHooksSettings,
		"--add-dir", cfg.WorkDir,
		"--add-dir", cfg.RalphDir,
		"--allowedTools", strings.Join(IterationAllowedTools, ","),
		"--disallowedTools", strings.Join(IterationDisallowedTools, ","),
		"--json-schema", cfg.completionSchema(),
	}
	if cfg.Model != "" {
		args = append(args, "--model", cfg.Model)
	}
	if cfg.Effort != "" {
		args = append(args, "--effort", cfg.Effort)
	}
	args = append(args, SpendArgs(cfg.MaxBudgetUSD, cfg.FallbackModel)...)
	if cfg.ResumeSessionID != "" {
		args = append(args, "--resume", cfg.ResumeSessionID)
	}
	return append(args, "-p", cfg.Prompt)
}

// Run spawns a Claude process and returns when it exits, delivers its
// structured completion, or is killed (idle, wall-clock, rate limit,
// compaction, user feedback). Completion is read from the agent's structured
// output in the first completing result event of the raw log.
func (r *Runner) Run(cfg RunConfig) (Result, error) {
	// Worktree invariant: refuse to spawn an agent in the project root or
	// with an empty cwd. See Runner.ProjectDir for rationale.
	if cfg.WorkDir == "" {
		return Result{}, fmt.Errorf("agent spawn refused: WorkDir is empty (worktree setup must have failed)")
	}
	if r.ProjectDir != "" && cfg.WorkDir == r.ProjectDir {
		return Result{}, fmt.Errorf("agent spawn refused: WorkDir == ProjectDir (%s) — worktree setup must have failed", cfg.WorkDir)
	}
	if cfg.Ctx == nil {
		cfg.Ctx = context.Background()
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 2 * time.Second
	}

	rawLog, err := os.OpenFile(cfg.RawLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return Result{}, fmt.Errorf("opening raw log: %w", err)
	}
	defer rawLog.Close()

	var runLogStart int64
	if info, err := rawLog.Stat(); err == nil {
		runLogStart = info.Size()
	}

	r.Logger.Emit(logging.Opts{Domain: logging.LLM, Model: cfg.Model},
		"Invoking claude with prompt size %dB, workDir %s, model %s", len(cfg.Prompt), cfg.WorkDir, cfg.Model)

	var cmd *exec.Cmd
	if r.CmdFactory != nil {
		cmd = r.CmdFactory(cfg, rawLog)
	} else {
		cmd = exec.Command("claude", agentArgs(cfg)...)
		cmd.Dir = cfg.WorkDir
		cmd.Env = buildAgentEnv(cfg.WorkDir)
		cmd.Stdin = nil
		cmd.Stdout = rawLog
		cmd.Stderr = rawLog
		// Start in its own process group so we can signal it cleanly.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}

	versionCtx, versionCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer versionCancel()
	if out, err := exec.CommandContext(versionCtx, "claude", "--version").Output(); err != nil {
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Model: cfg.Model}, "claude --version failed: %v", err)
	} else {
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Model: cfg.Model}, "Using claude binary version %s", strings.TrimSpace(string(out)))
	}

	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("starting claude: %w", err)
	}
	r.Logger.Emit(logging.Opts{Domain: logging.LLM, Model: cfg.Model}, "Claude started (PID: %d)", cmd.Process.Pid)

	// Record stream start time for the filter.
	_ = os.WriteFile(filepath.Join(cfg.RalphDir, ".stream-start"),
		[]byte(fmt.Sprintf("%d", time.Now().Unix())), 0o644)

	// Stop any goroutines left from a previous Run() to prevent accumulation.
	r.StopStreaming()

	// Start stream filter BEFORE Claude begins writing so it catches all
	// output (mirrors the bash fix for the tail -f race).
	filterStop := make(chan struct{})
	filterDone := r.startStreamFilter(cfg, filterStop)

	// Start optional terminal tail (pure Go — no external process to orphan).
	tailStop := make(chan struct{})
	var tailDone <-chan struct{}
	if cfg.LogFile != "" {
		tailDone = startTailGoroutine(cfg.LogFile, tailStop)
	}

	// Track goroutines at the Runner level so StopStreaming() can drain them
	// if a nested Run() (e.g. a fix agent spawned from OnComplete) needs to
	// start before this Run() returns.
	r.mu.Lock()
	r.filterStop = filterStop
	r.filterDone = filterDone
	r.tailStop = tailStop
	r.tailDone = tailDone
	r.mu.Unlock()

	// Poll for signals or process exit.
	result := r.poll(cmd, cfg, runLogStart)

	// Stop streaming goroutines and drain remaining output.
	r.StopStreaming()

	// Close stdin pipe so the agent sees EOF. Safe to call after process exit.
	r.mu.Lock()
	if r.stdinPipe != nil {
		r.stdinPipe.Close()
		r.stdinPipe = nil
	}
	r.mu.Unlock()

	if !result.FeedbackKill && !result.Killed() {
		result = r.readCompletion(cfg, runLogStart, result)
	}

	// Check for Claude rate limit in the raw log output. Runs even when the
	// session was classified as an idle timeout — a server-side throttle can
	// stall output long enough for the idle watchdog to fire before the
	// throttle evidence (JSON rate_limit_event or plaintext "hit your limit")
	// is scanned in real time, so this fallback reclassifies the result
	// instead of letting the throttle masquerade as an idle timeout.
	if !result.Completed {
		if runLog, err := readLogFrom(cfg.RawLog, runLogStart); err == nil {
			if resetAt, found := ScanRawLogForRateLimit(runLog, time.Now()); found {
				result.RateLimited = true
				result.ResetAt = resetAt
				result.IdleTimeout = false
				r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Claude rate limit detected — resets at %s", resetAt.Format("3:04pm"))
			}
		}
	}

	// With auto-compaction disabled, an oversized task fails hard at the
	// model's context window instead of being silently summarized. Route that
	// failure through the same too-big handling as a real-time "compacting" event.
	if !result.Completed && !result.VerificationFailed && !result.Interrupted && !result.Compacted && !result.IdleTimeout && !result.RateLimited {
		if runLog, err := readLogFrom(cfg.RawLog, runLogStart); err == nil {
			if containsPromptTooLong(runLog) {
				result.Compacted = true
				r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Context window exceeded — task too big")
			}
		}
	}

	if result.SessionID == "" {
		if runLog, err := readLogFrom(cfg.RawLog, runLogStart); err == nil {
			result.SessionID = firstSessionID(runLog)
		}
	}

	return result, nil
}

// SpendArgs returns the CLI flags for the opt-in spend cap and fallback
// models, omitting each when unset. The CLI honors the cap only with --print.
func SpendArgs(maxBudgetUSD float64, fallbackModel string) []string {
	var args []string
	if maxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(maxBudgetUSD, 'f', -1, 64))
	}
	if fallbackModel != "" {
		args = append(args, "--fallback-model", fallbackModel)
	}
	return args
}

func readLogFrom(path string, offset int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(f)
	return string(data), err
}

// containsPromptTooLong reports whether the raw agent output contains
// Claude Code's hard-limit failure message. This fires only when
// auto-compaction is disabled (DISABLE_AUTO_COMPACT=1) and the agent's
// context exceeds the model's context window — with compaction enabled, the
// agent is summarized instead and this string never appears.
func containsPromptTooLong(logContent string) bool {
	return strings.Contains(strings.ToLower(logContent), "prompt is too long")
}

// startStreamFilter launches a goroutine that tails the raw log and writes
// filtered human-readable output to LogFile. Uses a pure Go implementation
// (no external processes) to avoid orphaned tail/jq/perl/sed processes that
// accumulated across iterations. The goroutine keeps reading until stop is
// closed, then drains any remaining content. Returns a channel that closes
// when the filter is done.
func (r *Runner) startStreamFilter(cfg RunConfig, stop <-chan struct{}) <-chan struct{} {
	done := make(chan struct{})
	if cfg.LogFile == "" {
		close(done)
		return done
	}

	go func() {
		defer close(done)
		filterStreamJSON(cfg.RawLog, cfg.LogFile, cfg.WorkDir, cfg.Verbose, stop)
	}()

	return done
}

// --- Process lifecycle helpers ---

func processAlive(cmd *exec.Cmd) bool {
	if cmd.Process == nil {
		return false
	}
	// Signal 0 checks if process exists without sending a signal.
	return cmd.Process.Signal(syscall.Signal(0)) == nil
}

// gracefulKill sends SIGTERM, waits briefly, then SIGKILL if needed.
// processDone should be a channel that closes when cmd.Wait() completes
// (from the poll goroutine) to avoid concurrent Wait() calls.
func gracefulKill(cmd *exec.Cmd, processDone <-chan struct{}) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-processDone:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
	}
}

// stopProcessGroup kills cmd and all its descendants and reaps cmd.
func stopProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	killProcessTree(cmd)
	_ = cmd.Wait()
}

// killProcessTree signals cmd and all its descendants with SIGKILL without
// reaping cmd, for callers whose own goroutine owns cmd.Wait(). Uses multiple
// mechanisms for reliability: pkill -P (by parent PID, matching bash ralph's
// cleanup pattern), process group kill, and direct kill.
func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid

	// Kill children by parent PID first (matches bash ralph's pkill -P
	// pattern). This is more reliable on macOS than process group killing
	// alone for bash pipeline children (tail, jq, perl, sed).
	_ = exec.Command("pkill", "-9", "-P", fmt.Sprintf("%d", pid)).Run()

	// Kill the entire process group (negative PID). Catches any processes
	// still in the group that pkill -P may have missed.
	_ = syscall.Kill(-pid, syscall.SIGKILL)

	// Direct kill as final fallback.
	_ = cmd.Process.Kill()
}
