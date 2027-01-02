package verify

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/brokenalarms/ralph/internal/config"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/prompt"
)

// killProcessGroup configures cmd to run in its own process group and sets
// Cancel to kill the entire group (not just the direct child). This ensures
// grandchild processes spawned by npm/make are cleaned up on timeout.
func killProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// Model IDs used as defaults for verification escalation.
const (
	ModelHaiku  = config.ModelHaiku
	ModelSonnet = config.ModelSonnet
	ModelOpus   = config.ModelOpus
)

// ModelShortName extracts a friendly name from a model ID string.
// "claude-sonnet-4-5-20241022" → "sonnet", "claude-haiku-4-5-20251001" → "haiku".
// Returns the full ID if no known family is found.
func ModelShortName(model string) string {
	return config.ModelShortName(model)
}

// Result describes the outcome of a post-signal verification.
type Result struct {
	Passed        bool
	NoDiff        bool // true when verification passed because no diff was found
	ScriptMissing bool // true when no ralph:verify script was found — not a test failure
	// Inconclusive is true when the check could not reach a verdict (the LLM
	// query failed or its answer did not decode). It is never a pass; the
	// caller aborts verification rather than treating it as a rejection.
	Inconclusive bool
	Reason       string
	Details      string
	Command      string // the command that was run (e.g. "npm run ralph:verify")
	Dir          string // the directory the command ran in
}

// TestOutcome is what the orchestrator's own run of the project's test
// command reported for the tree under verification. The LLM verifier is told
// this outcome instead of running the test command itself.
type TestOutcome string

const (
	TestsPassed           TestOutcome = "passed"
	TestsFailed           TestOutcome = "failed"
	TestsSkippedNoCommand TestOutcome = "skipped-no-command"
	TestsNotRun           TestOutcome = "not-run"
)

// OutcomeOf classifies a test-run Result as a TestOutcome.
func OutcomeOf(r Result) TestOutcome {
	switch {
	case r.ScriptMissing:
		return TestsSkippedNoCommand
	case r.Passed:
		return TestsPassed
	default:
		return TestsFailed
	}
}

// TestCommand holds the detected test runner for a project.
type TestCommand struct {
	Cmd  string
	Args []string
	Dir  string // the directory where the command should be run
}

// detectScript checks each directory in order and returns a TestCommand for
// the first directory that contains npmScript in package.json or makeTarget
// in a Makefile. A Makefile may also spell the target as npmScript with an
// escaped colon (ralph\:verify); makeTarget wins when both are defined.
// Empty directories are skipped. Returns nil if nothing found.
func detectScript(npmScript, makeTarget string, dirs ...string) *TestCommand {
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if fileExists(filepath.Join(dir, "package.json")) && hasNPMScript(dir, npmScript) {
			return &TestCommand{Cmd: "npm", Args: []string{"run", npmScript}, Dir: dir}
		}
		if hasMakeTarget(dir, makeTarget) {
			return &TestCommand{Cmd: "make", Args: []string{makeTarget}, Dir: dir}
		}
		if hasEscapedMakeTarget(dir, npmScript) {
			return &TestCommand{Cmd: "make", Args: []string{npmScript}, Dir: dir}
		}
	}
	return nil
}

// DetectTestCommand looks for an explicit ralph:verify script in the project.
// Projects must declare what "verified" means — the loop does not guess.
// Script detection runs first; configVerify is a fallback used only when no
// ralph:verify script is found in package.json or Makefile.
// Accepts multiple directories checked in order; returns the first match.
// Returns nil if neither a ralph:verify script nor configVerify is present;
// callers should refuse to start the loop without a verify command.
func DetectTestCommand(configVerify string, dirs ...string) *TestCommand {
	if tc := detectScript("ralph:verify", "ralph-verify", dirs...); tc != nil {
		return tc
	}
	if configVerify != "" {
		parts := strings.Fields(configVerify)
		cmd := parts[0]
		args := parts[1:]
		dir := "."
		for _, d := range dirs {
			if d != "" {
				dir = d
				break
			}
		}
		return &TestCommand{Cmd: cmd, Args: args, Dir: dir}
	}
	return nil
}

// DetectPostTaskCommand returns the post-task command to run. Uses configPostTask
// (from config.toml or CLI) first; falls back to detecting a ralph:post-task
// script in the given directories. Returns empty string when nothing is configured.
func DetectPostTaskCommand(configPostTask string, dirs ...string) string {
	if configPostTask != "" {
		return configPostTask
	}
	tc := detectScript("ralph:post-task", "ralph-post-task", dirs...)
	if tc != nil {
		return tc.Cmd + " " + strings.Join(tc.Args, " ")
	}
	return ""
}

// DetectPostTask returns the TestCommand for the detected ralph:post-task
// script, including which directory it was found in. Returns nil if not found
// in any of the given directories. Does not consider the CLI fallback.
func DetectPostTask(dirs ...string) *TestCommand {
	return detectScript("ralph:post-task", "ralph-post-task", dirs...)
}

// DefaultTestIdleTimeout is how long the test command may print nothing before
// ralph treats it as hung. A suite that prints per test goes quiet only for
// one test's duration, so a few minutes of silence means a hang even on a
// heavily loaded machine.
const DefaultTestIdleTimeout = 3 * time.Minute

// RunTests executes the detected test command and returns the result.
// When configVerify is non-empty it is used as the command instead of detecting
// ralph:verify scripts. Accepts multiple directories checked in order — the command
// runs in the first directory where ralph:verify is found. Returns a failure if
// no ralph:verify command is detected.
//
// There is no overall time limit: a suite that keeps producing output runs to
// completion however long it takes. The command is stopped only when it
// produces no output at all for idleTimeout — a hung test or build step.
// RunTestsOpts configures RunTests.
type RunTestsOpts struct {
	IdleTimeout  time.Duration
	ConfigVerify string
	// Dirs are searched in order for the verify command; it runs in the first
	// one that has it.
	Dirs []string
	// Progress, when set, is kept up to date with the command's latest
	// non-empty output line while it runs.
	Progress *Progress
	// ChangedFiles, when non-nil, is passed to the command as CHANGED_FILES,
	// one path per line. Nil leaves CHANGED_FILES unset, which a project's
	// command reads as "check everything".
	ChangedFiles []string
}

// Progress holds the latest non-empty output line of a running verify
// command. It is safe to read from another goroutine while the command runs.
type Progress struct {
	mu     sync.Mutex
	latest string
}

// Latest returns the most recent non-empty output line, or "" before any.
func (p *Progress) Latest() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.latest
}

func (p *Progress) record(line string) {
	p.mu.Lock()
	p.latest = line
	p.mu.Unlock()
}

func RunTests(ctx context.Context, opts RunTestsOpts) Result {
	idleTimeout := opts.IdleTimeout
	tc := DetectTestCommand(opts.ConfigVerify, opts.Dirs...)
	if tc == nil {
		return Result{Passed: false, ScriptMissing: true, Reason: "no verify command found — add npm script \"ralph:verify\" to package.json, a Make target ralph-verify to the Makefile, or verify = in .ralph/config.toml"}
	}

	command := strings.TrimRight(tc.Cmd+" "+strings.Join(tc.Args, " "), " ")

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(ctx, tc.Cmd, tc.Args...)
	cmd.Dir = tc.Dir
	if opts.ChangedFiles != nil {
		cmd.Env = append(os.Environ(), "CHANGED_FILES="+strings.Join(opts.ChangedFiles, "\n"))
	}
	cmd.WaitDelay = 3 * time.Second
	killProcessGroup(cmd)

	tracker := newTestTracker(opts.Progress)
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout // merge stderr into stdout pipe

	if startErr := cmd.Start(); startErr != nil {
		return Result{
			Passed:  false,
			Reason:  fmt.Sprintf("failed to start test command: %v", startErr),
			Command: command,
			Dir:     tc.Dir,
		}
	}

	activity := make(chan struct{}, 1)
	idled := make(chan struct{})
	go stopWhenIdle(ctx, idleTimeout, activity, func() {
		close(idled)
		cancel()
	})

	scanner := bufio.NewScanner(activityReader{r: stdout, activity: activity})
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		tracker.observe(scanner.Text())
	}

	err := cmd.Wait()
	if err != nil {
		reason := fmt.Sprintf("test suite failed: %v", err)
		details := lastNLines(CollapsePassingTests(tracker.allOutput()), 30)
		if wasIdle(idled) {
			reason = fmt.Sprintf(
				"no test output for %s — a test or build step is hung. Do not run the full suite; run individual test files to isolate",
				idleTimeout.Truncate(time.Second),
			)
			details = tracker.timeoutSummary()
		}
		return Result{
			Passed:  false,
			Reason:  reason,
			Details: details,
			Command: command,
			Dir:     tc.Dir,
		}
	}

	return Result{Passed: true, Reason: "tests passed", Command: command, Dir: tc.Dir}
}

// RunPostTaskParams configures RunPostTask.
type RunPostTaskParams struct {
	PostTask    string
	WorktreeDir string
	ProjectDir  string
	Logger      *logging.Logger
}

// RunPostTask executes the post-task script if configured. Uses the PostTask
// config/CLI value first; falls back to detecting a ralph:post-task npm script
// or ralph-post-task Makefile target (worktree then project root). Runs in the
// worktree directory with RALPH_TASK_ID, RALPH_PR_NUMBER, and RALPH_MERGED env vars.
// Non-zero exit warns and continues.
func RunPostTask(ctx context.Context, p RunPostTaskParams, taskID string, prNumber int, merged bool) {
	var script string
	if p.PostTask != "" {
		script = p.PostTask
		p.Logger.Emit(logging.Opts{Domain: logging.PostTask}, "Using post_task config: %s (in %s)", script, p.WorktreeDir)
	} else {
		tc := DetectPostTask(p.WorktreeDir, p.ProjectDir)
		if tc != nil {
			script = tc.Cmd + " " + strings.Join(tc.Args, " ")
			p.Logger.Emit(logging.Opts{Domain: logging.PostTask}, "Detected ralph:post-task script: %s (in %s)", script, tc.Dir)
		}
	}
	if script == "" {
		p.Logger.Emit(logging.Opts{Domain: logging.PostTask}, "No post_task config and no npm script \"ralph:post-task\" or Make target ralph-post-task found — skipping post-task")
		return
	}
	prStr := strconv.Itoa(prNumber)
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Dir = p.WorktreeDir
	cmd.Env = append(os.Environ(),
		"RALPH_TASK_ID="+taskID,
		"RALPH_PR_NUMBER="+prStr,
		"RALPH_MERGED="+fmt.Sprintf("%t", merged),
		"RALPH_PROJECT_DIR="+p.ProjectDir,
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	p.Logger.Emit(logging.Opts{Domain: logging.PostTask}, "Running %s (task=%s pr=%d merged=%t)", script, taskID, prNumber, merged)
	if err := cmd.Run(); err != nil {
		p.Logger.Emit(logging.Opts{Domain: logging.PostTask, Level: logging.Warn}, "Script exited with error: %v", err)
	}
}

// CheckCommits returns a Result indicating whether HEAD moved since the
// given baseline revision. A signal with no new commits is suspicious.
// The caller pre-fetches headAfter so this function operates on data only.
func CheckCommits(headBefore, headAfter string) Result {
	if headBefore == "" {
		return Result{Passed: true, Reason: "no baseline to compare"}
	}
	if headAfter == "" {
		return Result{Passed: true, Reason: "could not read HEAD"}
	}

	if headBefore == headAfter {
		return Result{
			Passed: false,
			Reason: "no new commits — task signaled completion without code changes",
		}
	}

	return Result{Passed: true, Reason: "new commits detected"}
}

func hasMakeTarget(dir, target string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "Makefile"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, target+":") {
			return true
		}
	}
	return false
}

// hasEscapedMakeTarget matches a Makefile target whose colon is escaped
// (ralph\:verify); make runs it as the unescaped name.
func hasEscapedMakeTarget(dir, name string) bool {
	return hasMakeTarget(dir, strings.ReplaceAll(name, ":", `\:`))
}

func hasNPMScript(dir, script string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return false
	}
	return strings.Contains(string(data), fmt.Sprintf(`"%s"`, script))
}

func hasGoMod(dir string) bool {
	for d := dir; ; d = filepath.Dir(d) {
		if fileExists(filepath.Join(d, "go.mod")) {
			return true
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return false
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ReviewPromptInput is the pure-data input to BuildReviewPrompt. No
// callbacks, no functions, no module references — just the strings needed
// to fill in the verify-review.md template.
type ReviewPromptInput struct {
	PromptsDir  string
	Title       string
	Description string
	Acceptance  string
	Diff        string // pre-fetched diff
	DiffSource  string // "PR" or "iteration"
	TestOutcome string // rendered test-outcome status fragment
}

// BuildReviewPrompt loads prompts/verify-review.md from the configured
// promptsDir and substitutes task variables into the template. Pure
// function: data in, string out, no I/O beyond the template read, no LLM
// calls. Returns an error when a template file cannot be read — callers
// treat that as an infrastructure fault, not a review verdict.
//
// Diffs longer than 100000 characters are truncated with a marker.
func BuildReviewPrompt(in ReviewPromptInput) (string, error) {
	diff := in.Diff
	if len(diff) > 100000 {
		diff = diff[:100000] + "\n\n[diff truncated at 100000 chars]"
	}
	source := in.DiffSource
	if source == "" {
		source = "PR"
	}

	tmplPath := filepath.Join(in.PromptsDir, "verify-review.md")
	data, err := os.ReadFile(tmplPath)
	if err != nil {
		return "", fmt.Errorf("verify-review template not found: %s", tmplPath)
	}

	review, err := prompt.WithSharedFragments(in.PromptsDir, string(data))
	if err != nil {
		return "", err
	}
	review = strings.ReplaceAll(review, "{{TASK_TITLE}}", in.Title)
	review = strings.ReplaceAll(review, "{{TASK_DESCRIPTION}}", in.Description)
	review = strings.ReplaceAll(review, "{{ACCEPTANCE_CRITERIA}}", in.Acceptance)
	review = strings.ReplaceAll(review, "{{DIFF_SOURCE}}", source)
	review = strings.ReplaceAll(review, "{{TEST_OUTCOME}}", in.TestOutcome)
	review = strings.ReplaceAll(review, "{{DIFF}}", diff)
	return review, nil
}

// CompileCheck verifies that all packages (including test files) compile
// without running any tests. Checks Go projects via go test -run=^$ and
// TypeScript projects via tsc --noEmit (or npm run typecheck when available).
// Both checks run when a project contains both go.mod and tsconfig.json.
func CompileCheck(ctx context.Context, timeout time.Duration, dir string) Result {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	foundAny := false
	var commands []string

	goDir := findGoModDir(dir)
	if goDir != "" {
		foundAny = true
		commands = append(commands, "go test -run=^$ ./...")
		cmd := exec.CommandContext(ctx, "go", "test", "-run=^$", "-count=1", "./...")
		cmd.Dir = goDir
		cmd.WaitDelay = 3 * time.Second
		killProcessGroup(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return Result{
				Passed:  false,
				Reason:  "pre-push compile check failed: not all packages compile",
				Details: lastNLines(filterFailures(string(out)), 30),
				Command: strings.Join(commands, " + "),
				Dir:     dir,
			}
		}
	}

	if fileExists(filepath.Join(dir, "tsconfig.json")) {
		foundAny = true
		var tsCmd string
		var cmd *exec.Cmd
		if hasNPMScript(dir, "typecheck") {
			tsCmd = "npm run typecheck"
			cmd = exec.CommandContext(ctx, "npm", "run", "typecheck")
		} else {
			tsCmd = "tsc --noEmit"
			cmd = exec.CommandContext(ctx, "tsc", "--noEmit")
		}
		commands = append(commands, tsCmd)
		cmd.Dir = dir
		cmd.WaitDelay = 3 * time.Second
		killProcessGroup(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return Result{
				Passed:  false,
				Reason:  "pre-push TypeScript compile check failed",
				Details: lastNLines(string(out), 30),
				Command: strings.Join(commands, " + "),
				Dir:     dir,
			}
		}
	}

	if !foundAny {
		return Result{Passed: true, Reason: "no Go module or TypeScript project found — skipping compile check"}
	}
	return Result{Passed: true, Reason: "all packages compile", Command: strings.Join(commands, " + "), Dir: dir}
}

// findGoModDir locates the directory containing go.mod by checking the given
// directory, common subdirectories (e.g. go/), then walking up the tree.
func findGoModDir(dir string) string {
	if fileExists(filepath.Join(dir, "go.mod")) {
		return dir
	}
	goSubdir := filepath.Join(dir, "go")
	if fileExists(filepath.Join(goSubdir, "go.mod")) {
		return goSubdir
	}
	for d := filepath.Dir(dir); ; d = filepath.Dir(d) {
		if fileExists(filepath.Join(d, "go.mod")) {
			return d
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return ""
}

func filterFailures(s string) string {
	var kept []string
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "ok \t") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// activityReader signals activity on every read that returns output, so the
// idle watchdog sees progress byte by byte — a dot reporter printing a long
// run of dots without a newline is still making progress.
type activityReader struct {
	r        io.Reader
	activity chan<- struct{}
}

func (a activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		select {
		case a.activity <- struct{}{}:
		default:
		}
	}
	return n, err
}

// stopWhenIdle calls onIdle when no activity arrives for idleTimeout, and
// returns without calling it once ctx is done.
func stopWhenIdle(ctx context.Context, idleTimeout time.Duration, activity <-chan struct{}, onIdle func()) {
	timer := time.NewTimer(idleTimeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-activity:
			timer.Reset(idleTimeout)
		case <-timer.C:
			onIdle()
			return
		}
	}
}

func wasIdle(idled <-chan struct{}) bool {
	select {
	case <-idled:
		return true
	default:
		return false
	}
}

// CollapsePassingTests rewrites verbose test output for an agent reading a
// failure: go test -v's "=== RUN/PAUSE/CONT/NAME" lines are dropped and each
// run of consecutive passing-test lines becomes one line of dots with a
// count, so the lines around a failure are the failure itself. Failing tests,
// their output, FAIL lines and panics are kept verbatim.
func CollapsePassingTests(output string) string {
	var kept []string
	passed := 0
	flush := func() {
		if passed > 0 {
			kept = append(kept, fmt.Sprintf("%s (%d passed)", strings.Repeat(".", min(passed, 40)), passed))
			passed = 0
		}
	}
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "=== RUN"),
			strings.HasPrefix(trimmed, "=== PAUSE"),
			strings.HasPrefix(trimmed, "=== CONT"),
			strings.HasPrefix(trimmed, "=== NAME"):
			continue
		case strings.HasPrefix(trimmed, "--- PASS:"), strings.HasPrefix(trimmed, "--- SKIP:"):
			passed++
			continue
		}
		flush()
		kept = append(kept, line)
	}
	flush()
	return strings.Join(kept, "\n")
}

// testTracker observes test output line-by-line, tracking which test was last
// started (=== RUN), last completed (--- PASS/FAIL), and which packages
// passed. When the suite times out, timeoutSummary returns a focused report
// instead of a useless goroutine dump.
type testTracker struct {
	lastStarted   string // last "=== RUN   TestXxx" line
	lastCompleted string // last "--- PASS: TestXxx" or "--- FAIL: TestXxx" line
	passedPkgs    []string
	failedPkgs    []string
	lines         []string
	progress      *Progress
}

func newTestTracker(progress *Progress) *testTracker {
	return &testTracker{progress: progress}
}

func (t *testTracker) observe(line string) {
	t.lines = append(t.lines, line)
	trimmed := strings.TrimSpace(line)
	if trimmed != "" && t.progress != nil {
		t.progress.record(trimmed)
	}

	if strings.HasPrefix(trimmed, "=== RUN") {
		t.lastStarted = trimmed
	} else if strings.HasPrefix(trimmed, "--- PASS:") || strings.HasPrefix(trimmed, "--- FAIL:") {
		t.lastCompleted = trimmed
	} else if strings.HasPrefix(trimmed, "ok ") {
		t.passedPkgs = append(t.passedPkgs, trimmed)
	} else if strings.HasPrefix(trimmed, "FAIL\t") {
		t.failedPkgs = append(t.failedPkgs, trimmed)
	}
}

func (t *testTracker) allOutput() string {
	return strings.Join(t.lines, "\n")
}

func (t *testTracker) timeoutSummary() string {
	var b strings.Builder

	if t.lastCompleted != "" {
		fmt.Fprintf(&b, "Last completed test before timeout:\n  %s\n\n", t.lastCompleted)
	}
	if t.lastStarted != "" {
		fmt.Fprintf(&b, "Last started test (likely hanging):\n  %s\n\n", t.lastStarted)
	}
	if len(t.failedPkgs) > 0 {
		b.WriteString("Failed packages:\n")
		for _, f := range t.failedPkgs {
			fmt.Fprintf(&b, "  %s\n", f)
		}
		b.WriteString("\n")
	}
	if len(t.passedPkgs) > 0 {
		fmt.Fprintf(&b, "%d packages passed before timeout (skip these)\n", len(t.passedPkgs))
	}

	result := b.String()
	if result == "" {
		return lastNLines(t.allOutput(), 30)
	}
	return result
}

func lastNLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}
