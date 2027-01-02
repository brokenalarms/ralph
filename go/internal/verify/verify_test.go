package verify

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brokenalarms/ralph/internal/config"
)

// gitHeadRev returns the current HEAD revision of the repo at dir,
// shelling out to git so tests don't need a git package dependency.
func gitHeadRev(dir string) string {
	out, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	return strings.TrimSpace(string(out))
}

// DetectTestCommand finds a Makefile test target when present,
// proving ralph can auto-detect the project's test runner.
func TestDetectTestCommand_MakeVerify(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\tgo test ./...\n"), 0o644)

	tc := DetectTestCommand("", dir)
	if tc == nil {
		t.Fatal("expected test command, got nil")
	}
	if tc.Cmd != "make" || len(tc.Args) != 1 || tc.Args[0] != "ralph-verify" {
		t.Errorf("expected make ralph-verify, got %s %v", tc.Cmd, tc.Args)
	}
}

// DetectTestCommand finds npm run ralph:verify when package.json has the script.
func TestDetectTestCommand_NPM(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"ralph:verify":"jest && playwright test"}}`), 0o644)

	tc := DetectTestCommand("", dir)
	if tc == nil {
		t.Fatal("expected test command, got nil")
	}
	if tc.Cmd != "npm" || len(tc.Args) != 2 || tc.Args[0] != "run" || tc.Args[1] != "ralph:verify" {
		t.Errorf("expected npm run ralph:verify, got %s %v", tc.Cmd, tc.Args)
	}
}

// DetectTestCommand ignores npm test — only ralph:verify is accepted.
func TestDetectTestCommand_NPMTestIgnored(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"test":"jest"}}`), 0o644)

	tc := DetectTestCommand("", dir)
	if tc != nil {
		t.Errorf("expected nil when only npm test exists (no ralph:verify), got %s %v", tc.Cmd, tc.Args)
	}
}

// DetectTestCommand ignores go.mod — heuristic detection is removed.
func TestDetectTestCommand_GoModIgnored(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module test\n"), 0o644)

	tc := DetectTestCommand("", dir)
	if tc != nil {
		t.Errorf("expected nil when only go.mod exists (no ralph:verify), got %s %v", tc.Cmd, tc.Args)
	}
}

// DetectTestCommand returns nil when no ralph:verify script is found.
func TestDetectTestCommand_None(t *testing.T) {
	dir := t.TempDir()

	tc := DetectTestCommand("", dir)
	if tc != nil {
		t.Errorf("expected nil for empty dir, got %s %v", tc.Cmd, tc.Args)
	}
}

// DetectTestCommand with a configVerify override returns a TestCommand for the
// override command without requiring a ralph:verify script — enabling greenfield
// projects to pass the startup gate before any build system is in place.
func TestDetectTestCommand_ConfigVerifyOverride(t *testing.T) {
	dir := t.TempDir() // no ralph:verify script

	tc := DetectTestCommand("npm test", dir)
	if tc == nil {
		t.Fatal("expected non-nil TestCommand when configVerify is set")
	}
	if tc.Cmd != "npm" {
		t.Errorf("expected Cmd=npm, got %q", tc.Cmd)
	}
	if len(tc.Args) != 1 || tc.Args[0] != "test" {
		t.Errorf("expected Args=[test], got %v", tc.Args)
	}
	if tc.Dir != dir {
		t.Errorf("expected Dir=%q, got %q", dir, tc.Dir)
	}
}

// DetectTestCommand with configVerify="true" returns a no-op TestCommand that
// always exits 0 — the canonical way to skip verification in greenfield projects.
func TestDetectTestCommand_ConfigVerifyTrue(t *testing.T) {
	dir := t.TempDir() // no ralph:verify script

	tc := DetectTestCommand("true", dir)
	if tc == nil {
		t.Fatal("expected non-nil TestCommand when configVerify='true'")
	}
	if tc.Cmd != "true" {
		t.Errorf("expected Cmd=true, got %q", tc.Cmd)
	}
	if len(tc.Args) != 0 {
		t.Errorf("expected no args, got %v", tc.Args)
	}
}

// DetectTestCommand prefers a detected ralph:verify script over configVerify —
// config is a fallback only, not an override.
func TestDetectTestCommand_ScriptWinsOverConfig(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\tgo test ./...\n"), 0o644)

	tc := DetectTestCommand("true", dir)
	if tc == nil {
		t.Fatal("expected test command, got nil")
	}
	if tc.Cmd != "make" {
		t.Errorf("expected make (script detection wins), got %q — configVerify must not override a detected script", tc.Cmd)
	}
	if len(tc.Args) != 1 || tc.Args[0] != "ralph-verify" {
		t.Errorf("expected args=[ralph-verify], got %v", tc.Args)
	}
}

// Makefile must have a ralph-verify target, not just test.
func TestDetectTestCommand_MakefileTestTargetIgnored(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("test:\n\tgo test ./...\n"), 0o644)

	tc := DetectTestCommand("", dir)
	if tc != nil {
		t.Errorf("expected nil when Makefile has test but not ralph-verify, got %s %v", tc.Cmd, tc.Args)
	}
}

// RunTests with a configVerify override uses the override command instead of
// detecting ralph:verify — proving the config override flows through to execution.
func TestRunTests_ConfigVerifyOverride(t *testing.T) {
	dir := t.TempDir() // no ralph:verify script

	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 5*time.Minute, ConfigVerify: "true", Dirs: []string{dir}})
	if !result.Passed {
		t.Errorf("expected pass with configVerify=true, got: %s", result.Reason)
	}
	if result.ScriptMissing {
		t.Error("expected ScriptMissing=false when configVerify is set")
	}
	if result.Command != "true" {
		t.Errorf("expected Command=true, got %q", result.Command)
	}
}

// RunTests passes when a test command succeeds, proving the happy path
// where Claude's fix is verified by the test suite.
func TestRunTests_PassingTests(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\ttrue\n"), 0o644)

	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 5*time.Minute, ConfigVerify: "", Dirs: []string{dir}})
	if !result.Passed {
		t.Errorf("expected tests to pass, got: %s", result.Reason)
	}
}

// The default idle limit is 3 minutes of silence: a suite that prints per
// test only goes quiet for one test's duration, so that much silence means a
// hang even on a loaded machine, while a long but progressing suite is never
// cut off.
func TestTestIdleTimeout_Default(t *testing.T) {
	defaults := config.Defaults()
	if defaults.TestIdleTimeout != 3*time.Minute {
		t.Errorf("config.Defaults().TestIdleTimeout = %v, want 3m", defaults.TestIdleTimeout)
	}
	if DefaultTestIdleTimeout != defaults.TestIdleTimeout {
		t.Errorf("DefaultTestIdleTimeout = %v, want it to match the config default %v", DefaultTestIdleTimeout, defaults.TestIdleTimeout)
	}
	if defaults.CompileCheckTimeout != 60*time.Second {
		t.Errorf("config.Defaults().CompileCheckTimeout = %v, want 60s", defaults.CompileCheckTimeout)
	}
}

// RunTests stops a test command that prints nothing for the idle timeout,
// proving that a hanging test suite (unresolved promise, open handle) doesn't
// block the loop indefinitely.
func TestRunTests_Timeout(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\tsleep 1\n"), 0o644)

	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 50*time.Millisecond, ConfigVerify: "", Dirs: []string{dir}})
	if result.Passed {
		t.Error("expected tests to fail when timeout expires")
	}
	if !strings.Contains(result.Reason, "no test output for") {
		t.Errorf("expected inactivity reason, got: %s", result.Reason)
	}
	if !strings.Contains(result.Reason, "run individual test files to isolate") {
		t.Errorf("expected isolation guidance in reason, got: %s", result.Reason)
	}
}

// RunTests kills grandchild processes on timeout, not just the direct child.
// Before the fix, exec.CommandContext sent SIGKILL only to the direct child
// (make/npm), leaving grandchildren alive and holding the stdout pipe open —
// causing RunTests to block indefinitely.
func TestRunTests_TimeoutKillsGrandchildren(t *testing.T) {
	dir := t.TempDir()
	// The Makefile spawns a background sleep (grandchild) that would hold the
	// pipe open for 60s if not killed via process group.
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte(
		"ralph-verify:\n\tsleep 60 & sleep 60\n",
	), 0o644)

	start := time.Now()
	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 200*time.Millisecond, ConfigVerify: "", Dirs: []string{dir}})
	elapsed := time.Since(start)

	if result.Passed {
		t.Error("expected timeout failure")
	}
	if elapsed > 5*time.Second {
		t.Errorf("RunTests took %s — grandchild processes likely held the pipe open past timeout", elapsed)
	}
}

// RunTests fails when context is cancelled, proving that Ctrl-C
// stops a long-running test suite instead of blocking indefinitely.
func TestRunTests_CancelledContext(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\tsleep 1\n"), 0o644)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result := RunTests(ctx, RunTestsOpts{IdleTimeout: 5*time.Minute, ConfigVerify: "", Dirs: []string{dir}})
	if result.Passed {
		t.Error("expected tests to fail with cancelled context")
	}
}

// RunTests fails when the test command exits non-zero, proving that
// ralph will reject Claude's completion signal when tests are broken.
func TestRunTests_FailingTests(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\tfalse\n"), 0o644)

	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 5*time.Minute, ConfigVerify: "", Dirs: []string{dir}})
	if result.Passed {
		t.Error("expected tests to fail")
	}
	if !strings.Contains(result.Reason, "test suite failed") {
		t.Errorf("unexpected reason: %s", result.Reason)
	}
}

// RunTests fails when no ralph:verify script is found — projects must
// declare their verify command explicitly.
func TestRunTests_NoTestRunner(t *testing.T) {
	// Proves: when no ralph:verify script exists, Result.ScriptMissing is set
	// so callers can distinguish configuration errors from test failures.
	dir := t.TempDir()

	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 5*time.Minute, ConfigVerify: "", Dirs: []string{dir}})
	if result.Passed {
		t.Error("expected failure when no ralph:verify script found")
	}
	if !result.ScriptMissing {
		t.Error("expected ScriptMissing=true when no ralph:verify script found")
	}
}

// DetectPostTaskCommand returns "npm run ralph:post-task" when package.json has the script.
func TestDetectPostTaskCommand_NPM(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"ralph:post-task":"node ./scripts/post-task.js"}}`), 0o644)

	got := DetectPostTaskCommand("", dir)
	if got != "npm run ralph:post-task" {
		t.Errorf("expected 'npm run ralph:post-task', got %q", got)
	}
}

// DetectPostTaskCommand returns "make ralph-post-task" when the Makefile target is present.
func TestDetectPostTaskCommand_Make(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-post-task:\n\t./scripts/post-task.sh\n"), 0o644)

	got := DetectPostTaskCommand("", dir)
	if got != "make ralph-post-task" {
		t.Errorf("expected 'make ralph-post-task', got %q", got)
	}
}

// DetectPostTaskCommand falls back to the CLI flag when no package.json script or Makefile target is found.
func TestDetectPostTaskCommand_CLIFallback(t *testing.T) {
	dir := t.TempDir()

	got := DetectPostTaskCommand("/path/to/post-task.sh", dir)
	if got != "/path/to/post-task.sh" {
		t.Errorf("expected CLI flag value, got %q", got)
	}
}

// DetectPostTaskCommand returns empty string when neither package.json script,
// Makefile target, nor CLI flag is present.
func TestDetectPostTaskCommand_None(t *testing.T) {
	dir := t.TempDir()

	got := DetectPostTaskCommand("", dir)
	if got != "" {
		t.Errorf("expected empty string, got %q", got)
	}
}

// DetectPostTaskCommand prefers the config/CLI value over ralph:post-task in package.json.
func TestDetectPostTaskCommand_ConfigTakesPriorityOverNPM(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"ralph:post-task":"node ./scripts/post-task.js"}}`), 0o644)

	got := DetectPostTaskCommand("/path/to/config-post-task.sh", dir)
	if got != "/path/to/config-post-task.sh" {
		t.Errorf("expected config value to take priority over package.json, got %q", got)
	}
}

// DetectTestCommand finds the script in a fallback directory when the primary
// directory does not have it — proving worktrees branched before ralph:verify
// was added still detect the script via the project root.
func TestDetectTestCommand_FallbackDir(t *testing.T) {
	primary := t.TempDir()   // simulates worktree — no ralph:verify
	fallback := t.TempDir()  // simulates project root — has ralph:verify
	os.WriteFile(filepath.Join(fallback, "Makefile"), []byte("ralph-verify:\n\tgo test ./...\n"), 0o644)

	tc := DetectTestCommand("", primary, fallback)
	if tc == nil {
		t.Fatal("expected test command via fallback dir, got nil")
	}
	if tc.Dir != fallback {
		t.Errorf("expected Dir=%q (fallback), got %q", fallback, tc.Dir)
	}
	if tc.Cmd != "make" {
		t.Errorf("expected make, got %s", tc.Cmd)
	}
}

// DetectPostTaskCommand finds the script in a fallback directory when the
// primary directory does not have it.
func TestDetectPostTaskCommand_FallbackDir(t *testing.T) {
	primary := t.TempDir()  // simulates worktree — no ralph:post-task
	fallback := t.TempDir() // simulates project root — has ralph:post-task
	os.WriteFile(filepath.Join(fallback, "package.json"), []byte(`{"scripts":{"ralph:post-task":"node ./scripts/post-task.js"}}`), 0o644)

	got := DetectPostTaskCommand("", primary, fallback)
	if got != "npm run ralph:post-task" {
		t.Errorf("expected 'npm run ralph:post-task' via fallback, got %q", got)
	}
}

// CheckCommits fails when HEAD hasn't moved since the baseline, catching
// the case where Claude signals completion without making code changes.
func TestCheckCommits_NoNewCommits(t *testing.T) {
	dir := setupGitRepo(t)
	head := gitHeadRev(dir)

	result := CheckCommits(head, head)
	if result.Passed {
		t.Error("expected failure when HEAD hasn't moved")
	}
	if !strings.Contains(result.Reason, "no new commits") {
		t.Errorf("unexpected reason: %s", result.Reason)
	}
}

// CheckCommits passes when HEAD has advanced, confirming that Claude
// produced actual code changes before signaling completion.
func TestCheckCommits_WithNewCommits(t *testing.T) {
	dir := setupGitRepo(t)
	headBefore := gitHeadRev(dir)

	// Make a new commit
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("change"), 0o644)
	exec.Command("git", "-C", dir, "add", ".").Run()
	exec.Command("git", "-C", dir, "commit", "-m", "new").Run()

	result := CheckCommits(headBefore, gitHeadRev(dir))
	if !result.Passed {
		t.Errorf("expected pass with new commits, got: %s", result.Reason)
	}
}

// CheckCommits passes when no baseline is provided (first iteration),
// so we don't block on edge cases.
func TestCheckCommits_EmptyBaseline(t *testing.T) {
	result := CheckCommits("", "abc123")
	if !result.Passed {
		t.Errorf("expected pass with empty baseline, got: %s", result.Reason)
	}
}

func TestLastNLines(t *testing.T) {
	input := "line1\nline2\nline3\nline4\nline5"
	got := lastNLines(input, 3)
	if got != "line3\nline4\nline5" {
		t.Errorf("expected last 3 lines, got: %q", got)
	}
}

func TestLastNLines_ShortInput(t *testing.T) {
	input := "line1\nline2"
	got := lastNLines(input, 5)
	if got != input {
		t.Errorf("expected full input, got: %q", got)
	}
}

// filterFailures strips passing "ok" package lines from go test output,
// keeping only FAIL lines and error details visible in compile check logs.
func TestTestTracker_TimeoutSummary(t *testing.T) {
	tracker := newTestTracker(nil)
	lines := []string{
		"=== RUN   TestAlpha",
		"--- PASS: TestAlpha (0.01s)",
		"=== RUN   TestBeta",
		"--- PASS: TestBeta (0.02s)",
		"ok \tgithub.com/example/pkg1\t0.05s",
		"=== RUN   TestGamma",
		"--- PASS: TestGamma (0.01s)",
		"=== RUN   TestDelta",
		// TestDelta never completes — this is the hanging test
	}
	for _, line := range lines {
		tracker.observe(line)
	}

	summary := tracker.timeoutSummary()
	if !strings.Contains(summary, "TestGamma") {
		t.Errorf("expected last completed test TestGamma in summary, got:\n%s", summary)
	}
	if !strings.Contains(summary, "TestDelta") {
		t.Errorf("expected last started test TestDelta in summary, got:\n%s", summary)
	}
	if !strings.Contains(summary, "likely hanging") {
		t.Errorf("expected 'likely hanging' label in summary, got:\n%s", summary)
	}
	if !strings.Contains(summary, "1 packages passed") {
		t.Errorf("expected passed package count in summary, got:\n%s", summary)
	}
}

func TestFilterFailures(t *testing.T) {
	input := strings.Join([]string{
		"ok \tgithub.com/example/pkg1\t0.003s",
		"ok \tgithub.com/example/pkg2\t0.001s",
		"FAIL\tgithub.com/example/pkg3 [build failed]",
		"# github.com/example/pkg3",
		"./broken.go:5:2: undefined: missing",
		"ok \tgithub.com/example/pkg4\t0.002s",
		"FAIL",
	}, "\n")

	got := filterFailures(input)
	if strings.Contains(got, "ok \t") {
		t.Errorf("expected passing packages removed, got: %q", got)
	}
	if !strings.Contains(got, "FAIL\tgithub.com/example/pkg3") {
		t.Error("expected FAIL line preserved")
	}
	if !strings.Contains(got, "undefined: missing") {
		t.Error("expected error detail preserved")
	}
}

// filterFailures returns input unchanged when there are no passing packages.
func TestFilterFailures_NoPassingLines(t *testing.T) {
	input := "FAIL\tpkg [build failed]\n# pkg\n./x.go:1: error"
	got := filterFailures(input)
	if got != input {
		t.Errorf("expected unchanged output, got: %q", got)
	}
}

// BuildReviewPrompt includes guidance that prompt/config changes are valid
// implementations and that code-specific criteria (tests, error handling)
// should not be required for non-code changes.
func TestBuildReviewPrompt_PromptChangeGuidance(t *testing.T) {
	promptsDir := filepath.Join("..", "..", "cmd", "ralph", "prompts")

	prompt, err := BuildReviewPrompt(ReviewPromptInput{
		PromptsDir:  promptsDir,
		Title:       "Update agent instructions",
		Description: "Change the prompt template",
		DiffSource:  "PR",
		Diff:        "diff content",
	})
	if err != nil {
		t.Fatalf("BuildReviewPrompt error: %v", err)
	}

	checks := []struct {
		desc    string
		snippet string
	}{
		{"acknowledges prompt changes as valid", "prompt or configuration changes"},
		{"scopes test requirement to code", "code changes include tests"},
		{"mentions markdown as valid", "markdown"},
	}
	for _, c := range checks {
		if !strings.Contains(strings.ToLower(prompt), strings.ToLower(c.snippet)) {
			t.Errorf("prompt missing guidance: %s (looked for %q)", c.desc, c.snippet)
		}
	}
}

// The verifier judges reuse by the same guide the coding agent was given. A
// diff that itself contains the guide's placeholder is shown to the reviewer
// as written, since only the template's own placeholder is filled in.
func TestBuildReviewPrompt_FillsInReuseGuide(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "verify-review.md"), []byte("GUIDE: {{REUSE_GUIDE}}\nDIFF: {{DIFF}}"), 0o644)
	os.WriteFile(filepath.Join(dir, "reuse-guide.md"), []byte("use, widen, split or keep apart\n"), 0o644)

	got, err := BuildReviewPrompt(ReviewPromptInput{PromptsDir: dir, Diff: "+{{REUSE_GUIDE}}"})
	if err != nil {
		t.Fatalf("BuildReviewPrompt error: %v", err)
	}
	if want := "GUIDE: use, widen, split or keep apart\nDIFF: +{{REUSE_GUIDE}}"; got != want {
		t.Errorf("prompt = %q, want %q", got, want)
	}
}

// The verifier rejects dead code a diff leaves behind by the same rule the
// coding agent and the task manager work from: the real template takes in
// every line of dead-code.md and no placeholder is left for it.
func TestBuildReviewPrompt_FillsInDeadCodeRule(t *testing.T) {
	promptsDir := filepath.Join("..", "..", "cmd", "ralph", "prompts")
	got, err := BuildReviewPrompt(ReviewPromptInput{PromptsDir: promptsDir, Diff: "diff content"})
	if err != nil {
		t.Fatalf("BuildReviewPrompt error: %v", err)
	}
	rule, err := os.ReadFile(filepath.Join(promptsDir, "dead-code.md"))
	if err != nil {
		t.Fatalf("reading dead-code.md: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(rule)), "\n") {
		if !strings.Contains(got, line) {
			t.Errorf("verify prompt is missing a line of dead-code.md: %q", line)
		}
	}
	if strings.Contains(got, "{{DEAD_CODE_RULE}}") {
		t.Error("verify prompt still holds the {{DEAD_CODE_RULE}} placeholder")
	}
}

// BuildReviewPrompt returns an error when the verify-review.md template is
// missing, instead of falling back to a divergent inline prompt — the
// caller (Verifier.LLMVerify) treats this as an infrastructure fault.
func TestBuildReviewPrompt_MissingTemplate(t *testing.T) {
	_, err := BuildReviewPrompt(ReviewPromptInput{
		PromptsDir:  "/nonexistent",
		Title:       "task title",
		Description: "task desc",
		DiffSource:  "iteration",
		Diff:        "some diff",
	})
	if err == nil {
		t.Error("expected error when verify-review.md template is missing")
	}
}

// ModelShortName extracts a human-friendly name from a full model ID,
// so log lines show "haiku" instead of "claude-haiku-4-5-20251001".
func TestModelShortName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{ModelHaiku, "haiku"},
		{ModelSonnet, "sonnet"},
		{"claude-opus-4-6-20260101", "opus"},
		{"unknown-model-v1", "unknown-model-v1"},
	}
	for _, tt := range tests {
		got := ModelShortName(tt.input)
		if got != tt.want {
			t.Errorf("ModelShortName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

// CompileCheck passes when all Go packages compile, ensuring interface
// stubs across every test package are up to date before pushing.
func TestCompileCheck_PassingProject(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testmod\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main_test.go"), []byte("package main\nimport \"testing\"\nfunc TestNoop(t *testing.T) {}\n"), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Errorf("expected compile check to pass, got: %s\n%s", result.Reason, result.Details)
	}
}

// CompileCheck fails when a test file has a compilation error, catching
// the exact scenario where an interface method is added but a stub is missing.
func TestCompileCheck_BrokenStub(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testmod\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main_test.go"), []byte("package main\nimport \"testing\"\nfunc TestBroken(t *testing.T) { undefined() }\n"), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if result.Passed {
		t.Error("expected compile check to fail for broken test file")
	}
	if !strings.Contains(result.Reason, "compile check failed") {
		t.Errorf("expected compile-related reason, got: %s", result.Reason)
	}
}

// CompileCheck strips passing "ok" package lines from failure output so only
// the broken package details appear in logs.
func TestCompileCheck_FiltersPassingPackages(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testmod\n\ngo 1.21\n"), 0o644)
	// good package compiles fine
	goodDir := filepath.Join(dir, "good")
	os.MkdirAll(goodDir, 0o755)
	os.WriteFile(filepath.Join(goodDir, "good.go"), []byte("package good\n"), 0o644)
	os.WriteFile(filepath.Join(goodDir, "good_test.go"), []byte("package good\nimport \"testing\"\nfunc TestOk(t *testing.T) {}\n"), 0o644)
	// bad package has compile error
	badDir := filepath.Join(dir, "bad")
	os.MkdirAll(badDir, 0o755)
	os.WriteFile(filepath.Join(badDir, "bad.go"), []byte("package bad\n"), 0o644)
	os.WriteFile(filepath.Join(badDir, "bad_test.go"), []byte("package bad\nimport \"testing\"\nfunc TestBad(t *testing.T) { undefined() }\n"), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if result.Passed {
		t.Fatal("expected compile check to fail")
	}
	if strings.Contains(result.Details, "ok \t") {
		t.Errorf("expected passing packages filtered from details, got:\n%s", result.Details)
	}
	if !strings.Contains(result.Details, "FAIL") {
		t.Errorf("expected FAIL line in details, got:\n%s", result.Details)
	}
}

// CompileCheck finds go.mod in a go/ subdirectory, matching ralph's project
// layout where the Go module lives under go/ rather than the repo root.
func TestCompileCheck_GoSubdirectory(t *testing.T) {
	dir := t.TempDir()
	goDir := filepath.Join(dir, "go")
	os.MkdirAll(goDir, 0o755)
	os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module testmod\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(goDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Errorf("expected compile check to pass with go/ subdir, got: %s\n%s", result.Reason, result.Details)
	}
}

// CompileCheck passes for non-Go projects (no go.mod found).
func TestCompileCheck_NonGoProject(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{}`), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Errorf("expected pass for non-Go project, got: %s", result.Reason)
	}
}

// CompileCheck passes for a TypeScript project whose typecheck succeeds,
// proving type-correct TS code clears the pre-push gate.
func TestCompileCheck_TypeScriptPasses(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	os.WriteFile(filepath.Join(binDir, "tsc"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{}`), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Errorf("expected TypeScript compile check to pass, got: %s\n%s", result.Reason, result.Details)
	}
}

// CompileCheck fails for a TypeScript project with a type error, blocking
// push before CI catches it (e.g. TS2552 missing import).
func TestCompileCheck_TypeScriptFails(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	os.WriteFile(filepath.Join(binDir, "tsc"), []byte("#!/bin/sh\necho 'error TS2552: Cannot find name'\nexit 1\n"), 0o755)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{}`), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if result.Passed {
		t.Error("expected TypeScript compile check to fail for type error")
	}
	if !strings.Contains(result.Reason, "TypeScript") {
		t.Errorf("expected TypeScript-related reason, got: %s", result.Reason)
	}
	if !strings.Contains(result.Details, "TS2552") {
		t.Errorf("expected error detail in output, got: %s", result.Details)
	}
}

// CompileCheck uses npm run typecheck when package.json has a typecheck script,
// matching what CI runs instead of invoking tsc directly.
func TestCompileCheck_TypeScriptNPMTypecheck(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	// Fake npm that exits 0 when called as "npm run typecheck"
	os.WriteFile(filepath.Join(binDir, "npm"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{}`), 0o644)
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"typecheck":"tsc --noEmit"}}`), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Errorf("expected npm run typecheck to pass, got: %s\n%s", result.Reason, result.Details)
	}
}

// CompileCheck runs both Go and TypeScript checks when a project has both
// go.mod and tsconfig.json, so neither language escapes compile verification.
func TestCompileCheck_BothGoAndTypeScript(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	os.WriteFile(filepath.Join(binDir, "tsc"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testmod\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{}`), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Errorf("expected both checks to pass, got: %s\n%s", result.Reason, result.Details)
	}
}

// findGoModDir locates go.mod in the given directory, a go/ subdirectory,
// or a parent directory — proving ralph's nested layout is handled.
func TestFindGoModDir(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module test\n"), 0o644)
		if got := findGoModDir(dir); got != dir {
			t.Errorf("expected %s, got %s", dir, got)
		}
	})

	t.Run("go_subdir", func(t *testing.T) {
		dir := t.TempDir()
		goDir := filepath.Join(dir, "go")
		os.MkdirAll(goDir, 0o755)
		os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module test\n"), 0o644)
		if got := findGoModDir(dir); got != goDir {
			t.Errorf("expected %s, got %s", goDir, got)
		}
	})

	t.Run("not_found", func(t *testing.T) {
		dir := t.TempDir()
		if got := findGoModDir(dir); got != "" {
			t.Errorf("expected empty, got %s", got)
		}
	})
}

// RunTests kills the process group on timeout, ensuring that grandchild
// processes (e.g. a background sleep spawned by npm) cannot hold the stdout
// pipe's write end open and block scanner.Scan() indefinitely after the
// timeout fires.
func TestRunTests_GrandchildKilledOnTimeout(t *testing.T) {
	dir := t.TempDir()
	// ralph-verify starts a persistent background process then exits immediately.
	// Without Setpgid + group kill, the grandchild holds the write end of the
	// stdout pipe, so scanner.Scan() never gets EOF after the timeout fires.
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\tsleep 999 &\n"), 0o644)

	start := time.Now()
	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 200*time.Millisecond, ConfigVerify: "", Dirs: []string{dir}})
	elapsed := time.Since(start)

	if elapsed > 3*time.Second {
		t.Errorf("RunTests blocked for %v — grandchild held stdout pipe open after timeout", elapsed)
	}
	if result.Passed {
		t.Error("expected timeout failure, got pass")
	}
	if !strings.Contains(result.Reason, "no test output for") {
		t.Errorf("expected inactivity reason, got: %s", result.Reason)
	}
}

// RunTests populates Command and Dir so callers can log what was detected.
func TestRunTests_PopulatesCommandAndDir(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\ttrue\n"), 0o644)

	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 5*time.Minute, ConfigVerify: "", Dirs: []string{dir}})
	if result.Command != "make ralph-verify" {
		t.Errorf("expected Command='make ralph-verify', got %q", result.Command)
	}
	if result.Dir != dir {
		t.Errorf("expected Dir=%q, got %q", dir, result.Dir)
	}
}

// RunTests populates Command and Dir even when the test suite fails, so
// the caller can include the command in failure log lines.
func TestRunTests_PopulatesCommandOnFailure(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\tfalse\n"), 0o644)

	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 5*time.Minute, ConfigVerify: "", Dirs: []string{dir}})
	if result.Passed {
		t.Fatal("expected failure")
	}
	if result.Command != "make ralph-verify" {
		t.Errorf("expected Command='make ralph-verify' on failure, got %q", result.Command)
	}
	if result.Dir != dir {
		t.Errorf("expected Dir=%q, got %q", dir, result.Dir)
	}
}

// CompileCheck populates Command so callers can log the detected build tool.
func TestCompileCheck_PopulatesCommand_Go(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testmod\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Fatalf("expected pass, got: %s\n%s", result.Reason, result.Details)
	}
	if result.Command != "go test -run=^$ ./..." {
		t.Errorf("expected Command='go test -run=^$ ./...', got %q", result.Command)
	}
	if result.Dir != dir {
		t.Errorf("expected Dir=%q, got %q", dir, result.Dir)
	}
}

// CompileCheck includes the TypeScript command when a tsconfig.json is present.
func TestCompileCheck_PopulatesCommand_TS(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	os.WriteFile(filepath.Join(binDir, "tsc"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{}`), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Fatalf("expected pass, got: %s", result.Reason)
	}
	if result.Command != "tsc --noEmit" {
		t.Errorf("expected Command='tsc --noEmit', got %q", result.Command)
	}
}

// CompileCheck lists both commands when the project has Go and TypeScript.
func TestCompileCheck_PopulatesCommand_Both(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	os.WriteFile(filepath.Join(binDir, "tsc"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testmod\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{}`), 0o644)

	result := CompileCheck(context.Background(), 60*time.Second, dir)
	if !result.Passed {
		t.Fatalf("expected pass, got: %s", result.Reason)
	}
	if result.Command != "go test -run=^$ ./... + tsc --noEmit" {
		t.Errorf("expected compound Command, got %q", result.Command)
	}
}

func setupGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	exec.Command("git", "-C", dir, "init", "-b", "main").Run()
	exec.Command("git", "-C", dir, "config", "user.email", "test@test.com").Run()
	exec.Command("git", "-C", dir, "config", "user.name", "test").Run()
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("init"), 0o644)
	exec.Command("git", "-C", dir, "add", ".").Run()
	exec.Command("git", "-C", dir, "commit", "-m", "init").Run()
	return dir
}

// A suite that keeps printing is never stopped, however long it runs in
// total: on a loaded machine ralph's own suite once ran past the old
// 5-minute wall clock while still progressing, and was failed as a hang.
// Here the command runs for several times the idle limit, printing well
// within it, and must pass.
func TestRunTests_ProgressingSuiteOutlivesIdleTimeout(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte(
		"ralph-verify:\n\t@for i in 1 2 3 4 5 6 7 8 9 10; do echo \"--- PASS: Test$$i\"; sleep 0.1; done\n",
	), 0o644)

	start := time.Now()
	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 400*time.Millisecond, ConfigVerify: "", Dirs: []string{dir}})

	if !result.Passed {
		t.Fatalf("expected a progressing suite to pass, got: %s", result.Reason)
	}
	if elapsed := time.Since(start); elapsed < 800*time.Millisecond {
		t.Fatalf("suite finished in %s — it must have run longer than the idle limit for this test to prove anything", elapsed)
	}
}

// Progress is measured in output bytes, not lines: a dot reporter (tabi uses
// node --test-reporter=dot) prints a long run of dots with no newline, which
// is still a suite making progress.
func TestRunTests_OutputWithoutNewlinesCountsAsProgress(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte(
		"ralph-verify:\n\t@for i in 1 2 3 4 5 6 7 8 9 10; do printf .; sleep 0.1; done; echo\n",
	), 0o644)

	result := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 400*time.Millisecond, ConfigVerify: "", Dirs: []string{dir}})

	if !result.Passed {
		t.Fatalf("expected a dot-printing suite to pass, got: %s", result.Reason)
	}
}

// Failure output handed to an agent drops go test -v's per-test noise: each
// run of passing tests becomes one dots line with a count, and the failing
// test's block survives verbatim, so the last lines an agent reads are the
// failure rather than other packages' passes.
func TestCollapsePassingTests(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "=== RUN   TestOk%d\n--- PASS: TestOk%d (0.00s)\n", i, i)
	}
	b.WriteString("=== RUN   TestBroken\n")
	b.WriteString("    broken_test.go:12: want 2, got 3\n")
	b.WriteString("--- FAIL: TestBroken (0.01s)\n")
	b.WriteString("FAIL\n")
	b.WriteString("FAIL\tgithub.com/x/pkg\t0.2s\n")

	got := CollapsePassingTests(b.String())

	if strings.Contains(got, "=== RUN") {
		t.Errorf("RUN lines must be dropped, got:\n%s", got)
	}
	if strings.Count(got, "--- PASS") != 0 {
		t.Errorf("passing tests must be collapsed, got:\n%s", got)
	}
	if !strings.Contains(got, "(50 passed)") {
		t.Errorf("expected one collapsed line counting 50 passes, got:\n%s", got)
	}
	for _, want := range []string{"broken_test.go:12: want 2, got 3", "--- FAIL: TestBroken (0.01s)", "FAIL\tgithub.com/x/pkg\t0.2s"} {
		if !strings.Contains(got, want) {
			t.Errorf("failure line %q must be kept verbatim, got:\n%s", want, got)
		}
	}
}

// Proves a Makefile written with the escaped-colon spelling of the entry-point
// targets is detected and run as `make ralph:<name>`, while the hyphenated
// spelling wins when both are defined.
func TestDetectMakeTargetSpellings(t *testing.T) {
	cases := []struct {
		name     string
		makefile string
		want     string
	}{
		{"verify escaped", "ralph\\:verify:\n\ttrue\n", "ralph:verify"},
		{"verify hyphen", "ralph-verify:\n\ttrue\n", "ralph-verify"},
		{"verify both", "ralph\\:verify:\n\ttrue\nralph-verify:\n\ttrue\n", "ralph-verify"},
	}
	post := []struct {
		name     string
		makefile string
		want     string
	}{
		{"post-task escaped", "ralph\\:post-task:\n\ttrue\n", "ralph:post-task"},
		{"post-task hyphen", "ralph-post-task:\n\ttrue\n", "ralph-post-task"},
		{"post-task both", "ralph\\:post-task:\n\ttrue\nralph-post-task:\n\ttrue\n", "ralph-post-task"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "Makefile"), []byte(c.makefile), 0o644)
			tc := DetectTestCommand("", dir)
			if tc == nil || tc.Cmd != "make" || len(tc.Args) != 1 || tc.Args[0] != c.want {
				t.Fatalf("want make %s, got %+v", c.want, tc)
			}
		})
	}
	for _, c := range post {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "Makefile"), []byte(c.makefile), 0o644)
			tc := DetectPostTask(dir)
			if tc == nil || tc.Cmd != "make" || len(tc.Args) != 1 || tc.Args[0] != c.want {
				t.Fatalf("want make %s, got %+v", c.want, tc)
			}
		})
	}
}

// Proves the escaped target actually runs under make.
func TestRunTests_EscapedColonTarget(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph\\:verify:\n\ttrue\n"), 0o644)
	r := RunTests(context.Background(), RunTestsOpts{IdleTimeout: 30*time.Second, ConfigVerify: "", Dirs: []string{dir}})
	if !r.Passed || r.Command != "make ralph:verify" {
		t.Fatalf("got %+v", r)
	}
}
