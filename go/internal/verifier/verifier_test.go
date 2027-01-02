package verifier

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/verify"
)

// stubQuerier is a minimal Querier double that records the last prompt it
// received and plays back pre-configured structured outputs (or errors) in
// call order.
type stubQuerier struct {
	responses  []string
	errs       []error
	calls      int
	lastPrompt string
	lastSchema string
	lastTools  []string
}

func newStubQuerier(responses ...string) *stubQuerier {
	return &stubQuerier{responses: responses}
}

func newFailingQuerier(err error) *stubQuerier {
	return &stubQuerier{errs: []error{err}}
}

func (s *stubQuerier) Query(_ context.Context, cfg claude.QueryConfig) (json.RawMessage, error) {
	s.lastPrompt = cfg.Prompt
	s.lastSchema = cfg.Schema
	s.lastTools = cfg.AllowedTools
	idx := s.calls
	s.calls++
	if idx < len(s.errs) && s.errs[idx] != nil {
		return nil, s.errs[idx]
	}
	if idx < len(s.responses) {
		return json.RawMessage(s.responses[idx]), nil
	}
	return json.RawMessage(`{"verdict":"approve","reason":"default"}`), nil
}

func (s *stubQuerier) LastPrompt() string { return s.lastPrompt }
func (s *stubQuerier) Calls() int         { return s.calls }

func newTestVerifierWithPrompts(t *testing.T, promptsDir string, q Querier) *Verifier {
	t.Helper()
	return New(Config{
		PromptsDir: promptsDir,
	}, logging.NewWithWriter(io.Discard), nil, q)
}

// RunBaselineTests appends the passing-tests status line from the
// status-tests-pass.md prompt template — not a hardcoded Go string — so a
// distinctive marker written into the template must appear in the message.
func TestVerifier_RunBaselineTests_PassingTests_UsesTemplate(t *testing.T) {
	dir := t.TempDir()
	promptsDir := t.TempDir()

	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\ttrue\n"), 0o644)
	os.WriteFile(filepath.Join(promptsDir, "status-tests-pass.md"), []byte("- CUSTOM PASS MARKER"), 0o644)

	v := newTestVerifierWithPrompts(t, promptsDir, nil)
	result := v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})

	if !strings.Contains(result.Message, "CUSTOM PASS MARKER") {
		t.Errorf("expected message sourced from status-tests-pass.md template, got: %q", result.Message)
	}
}

// RunBaselineTests appends the failing-tests status line from the
// status-tests-failing.md prompt template.
func TestVerifier_RunBaselineTests_FailingTests_UsesTemplate(t *testing.T) {
	dir := t.TempDir()
	promptsDir := t.TempDir()

	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\t@echo 'boom' && exit 1\n"), 0o644)
	os.WriteFile(filepath.Join(promptsDir, "status-tests-failing.md"), []byte("- CUSTOM FAIL MARKER"), 0o644)

	v := newTestVerifierWithPrompts(t, promptsDir, nil)
	result := v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})

	if !strings.Contains(result.Message, "CUSTOM FAIL MARKER") {
		t.Errorf("expected message sourced from status-tests-failing.md template, got: %q", result.Message)
	}
	if !strings.Contains(result.Message, "boom") {
		t.Errorf("expected failure output included, got: %q", result.Message)
	}
}

// RunBaselineTests appends the compile-failing status line from the
// status-build-failing.md prompt template.
func TestVerifier_RunBaselineTests_CompileFailing_UsesTemplate(t *testing.T) {
	dir := t.TempDir()
	promptsDir := t.TempDir()

	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\ttrue\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module brokenpkg\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "broken.go"), []byte("package brokenpkg\n\nfunc Foo() int {\n\treturn \"not an int\"\n}\n"), 0o644)
	os.WriteFile(filepath.Join(promptsDir, "status-build-failing.md"), []byte("- CUSTOM COMPILE FAIL MARKER"), 0o644)

	v := newTestVerifierWithPrompts(t, promptsDir, nil)
	result := v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})

	if !strings.Contains(result.Message, "CUSTOM COMPILE FAIL MARKER") {
		t.Errorf("expected message sourced from status-build-failing.md template, got: %q", result.Message)
	}
}

// LLMVerify treats a missing verify-review.md template as an infrastructure
// fault: the result is Inconclusive and never a pass, so unverified work
// cannot be approved, and the querier is never called.
func TestVerifier_LLMVerify_MissingReviewTemplate_IsInconclusive(t *testing.T) {
	promptsDir := t.TempDir() // no verify-review.md written

	q := newStubQuerier(`{"verdict":"approve","reason":"should never be reached"}`)
	v := newTestVerifierWithPrompts(t, promptsDir, q)

	result, _ := v.LLMVerify(LLMVerifyOpts{
		Ctx:  context.Background(),
		Diff: "+ some diff",
	})

	assertInconclusive(t, result)
	if q.Calls() != 0 {
		t.Errorf("expected querier not to be called when template is missing, got %d calls", q.Calls())
	}
}

// A failed verifier query (CLI error, rate limit, error envelope) must not
// approve the work: the result is Inconclusive so the loop aborts and retries.
func TestVerifier_LLMVerify_QueryError_IsInconclusive(t *testing.T) {
	v := newTestVerifierWithPrompts(t, reviewPromptsDir(t), newFailingQuerier(errors.New("rate limited")))

	result, _ := v.LLMVerify(LLMVerifyOpts{Ctx: context.Background(), Diff: "+ some diff"})

	assertInconclusive(t, result)
}

// Structured output that is not a recognizable verdict is treated as no
// answer at all — Inconclusive, never a pass or a rejection.
func TestVerifier_LLMVerify_UndecodableVerdict_IsInconclusive(t *testing.T) {
	for name, raw := range map[string]string{
		"wrong shape":     `["approve"]`,
		"unknown verdict": `{"verdict":"maybe","reason":"unsure"}`,
	} {
		t.Run(name, func(t *testing.T) {
			v := newTestVerifierWithPrompts(t, reviewPromptsDir(t), newStubQuerier(raw))

			result, _ := v.LLMVerify(LLMVerifyOpts{Ctx: context.Background(), Diff: "+ some diff"})

			assertInconclusive(t, result)
		})
	}
}

// An approve verdict passes; a reject verdict fails with the reviewer's
// reason in Details, which is what the fix agent receives as feedback. The
// query carries the verdict schema so the CLI enforces the verdict shape.
func TestVerifier_LLMVerify_MapsVerdicts(t *testing.T) {
	approveQ := newStubQuerier(`{"verdict":"approve","reason":"all criteria met"}`)
	approved, _ := newTestVerifierWithPrompts(t, reviewPromptsDir(t), approveQ).
		LLMVerify(LLMVerifyOpts{Ctx: context.Background(), Diff: "+ some diff"})
	if !approved.Passed || approved.Inconclusive {
		t.Errorf("approve verdict: got Passed=%v Inconclusive=%v", approved.Passed, approved.Inconclusive)
	}
	if !strings.Contains(approved.Reason, "all criteria met") {
		t.Errorf("approve verdict reason not carried: %q", approved.Reason)
	}
	if approveQ.lastSchema != verdictSchema {
		t.Errorf("query schema = %q, want the verdict schema", approveQ.lastSchema)
	}

	rejected, _ := newTestVerifierWithPrompts(t, reviewPromptsDir(t), newStubQuerier(`{"verdict":"reject","reason":"missing tests"}`)).
		LLMVerify(LLMVerifyOpts{Ctx: context.Background(), Diff: "+ some diff"})
	if rejected.Passed || rejected.Inconclusive {
		t.Errorf("reject verdict: got Passed=%v Inconclusive=%v", rejected.Passed, rejected.Inconclusive)
	}
	if rejected.Details != "missing tests" {
		t.Errorf("reject Details = %q, want reviewer reason", rejected.Details)
	}
}

// A revise verdict is a suggestion about reuse. The first attempt sends the
// work back with the reviewer's reason and the note on how to answer it; a
// later attempt passes, so a difference of opinion never skips a task.
func TestVerifier_LLMVerify_ReviseSendsWorkBackOnce(t *testing.T) {
	dir := reviewPromptsDir(t)
	if err := os.WriteFile(filepath.Join(dir, "status-verify-revise.md"), []byte("HOW TO ANSWER"), 0o644); err != nil {
		t.Fatal(err)
	}
	revise := `{"verdict":"revise","reason":"make findProgram generic"}`
	v := newTestVerifierWithPrompts(t, dir, newStubQuerier(revise, revise))

	first, _ := v.LLMVerify(LLMVerifyOpts{Ctx: context.Background(), Diff: "+ some diff", Attempt: 1})
	if first.Passed || first.Inconclusive {
		t.Errorf("first attempt: got Passed=%v Inconclusive=%v, want the work sent back", first.Passed, first.Inconclusive)
	}
	for _, want := range []string{"make findProgram generic", "HOW TO ANSWER"} {
		if !strings.Contains(first.Details, want) {
			t.Errorf("first attempt Details = %q, want %q in it", first.Details, want)
		}
	}

	second, _ := v.LLMVerify(LLMVerifyOpts{Ctx: context.Background(), Diff: "+ some diff", Attempt: 2})
	if !second.Passed {
		t.Error("second attempt should pass: the agent has already had the suggestion")
	}
	if !strings.Contains(second.Reason, "make findProgram generic") {
		t.Errorf("second attempt Reason = %q, want the open suggestion kept for the log", second.Reason)
	}
}

// Both kinds of LLM verification can search the project. A diff review needs it
// to notice that the diff repeats code that already exists, which the diff
// alone cannot show; a no-code-needed check needs it to confirm the claim.
func TestVerifier_LLMVerify_CanSearchTheProject(t *testing.T) {
	cases := map[string]LLMVerifyOpts{
		"diff review":    {Ctx: context.Background(), Diff: "+ some diff"},
		"no code needed": {Ctx: context.Background(), NoCodeNeeded: true},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			q := newStubQuerier()
			newTestVerifierWithPrompts(t, reviewPromptsDir(t), q).LLMVerify(opts)
			for _, tool := range []string{"Read", "Grep", "Glob"} {
				if !slices.Contains(q.lastTools, tool) {
					t.Errorf("query tools = %v, want %s among them", q.lastTools, tool)
				}
			}
		})
	}
}

func reviewPromptsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "verify-review.md"), []byte("REVIEW {{DIFF}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func assertInconclusive(t *testing.T, result verify.Result) {
	t.Helper()
	if result.Passed {
		t.Errorf("expected Passed=false, got Passed=true (reason=%q)", result.Reason)
	}
	if !result.Inconclusive {
		t.Errorf("expected Inconclusive=true, got false (reason=%q)", result.Reason)
	}
}

// LLMVerify builds its prompt from the verify-review.md template — a
// distinctive marker written into the template must reach the querier
// alongside the substituted task title.
func TestVerifier_LLMVerify_UsesReviewTemplate(t *testing.T) {
	promptsDir := t.TempDir()
	os.WriteFile(filepath.Join(promptsDir, "verify-review.md"),
		[]byte("CUSTOM REVIEW MARKER\nTITLE: {{TASK_TITLE}}\nDIFF: {{DIFF}}"), 0o644)

	q := newStubQuerier(`{"verdict":"reject","reason":"rejected for testing"}`)
	v := newTestVerifierWithPrompts(t, promptsDir, q)

	result, _ := v.LLMVerify(LLMVerifyOpts{
		Ctx:   context.Background(),
		Title: "Fix the widget",
		Diff:  "+ some diff",
	})

	if !strings.Contains(q.LastPrompt(), "CUSTOM REVIEW MARKER") {
		t.Errorf("expected prompt sourced from verify-review.md template, got: %q", q.LastPrompt())
	}
	if !strings.Contains(q.LastPrompt(), "Fix the widget") {
		t.Errorf("expected task title substituted into prompt, got: %q", q.LastPrompt())
	}
	if result.Passed {
		t.Error("expected rejection to be reported (Passed=false)")
	}
}

// gitRun runs a git command in dir, failing the test on error.
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// initGitRepoForCache creates a real git repository at dir with one commit,
// so verify.TreeHash / verify.WorktreeClean (the green-tree cache's data
// source) have real git state to operate on. A local identity is configured
// so the commit succeeds regardless of the environment's global git config.
func initGitRepoForCache(t *testing.T, dir string) {
	t.Helper()
	gitRun(t, dir, "init")
	gitRun(t, dir, "config", "user.email", "test@example.com")
	gitRun(t, dir, "config", "user.name", "Test")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "init")
}

// writeCountingMakefile writes a ralph-verify Makefile target to dir that
// appends one line to counterFile (kept outside dir, so invocations don't
// dirty the git worktree under test) every time it runs.
func writeCountingMakefile(t *testing.T, dir, counterFile string) {
	t.Helper()
	makefile := fmt.Sprintf("ralph-verify:\n\t@echo run >> %s\n", counterFile)
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(makefile), 0o644); err != nil {
		t.Fatalf("write Makefile: %v", err)
	}
}

// countLines returns the number of lines in path, or 0 if it does not exist.
// Used to count real test-command invocations recorded by
// writeCountingMakefile's counter file.
func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read counter file: %v", err)
	}
	trimmed := strings.TrimRight(string(data), "\n")
	if trimmed == "" {
		return 0
	}
	return len(strings.Split(trimmed, "\n"))
}

// headSHA returns the commit SHA at HEAD in dir.
func headSHA(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-parse HEAD: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// The heartbeat line printed while tests run must show whole seconds only —
// ticker jitter of a few milliseconds past a tick must not leak into the
// printed duration (e.g. "1m0.001s elapsed" instead of "1m0s elapsed").
func TestFormatHeartbeatElapsed_TruncatesToWholeSeconds(t *testing.T) {
	got := formatHeartbeatElapsed(60*time.Second + time.Millisecond)
	if got != "1m0s" {
		t.Fatalf("expected jittered 60.001s to format as %q, got %q", "1m0s", got)
	}
}

// RunTests caches a green run keyed by tree hash: a second call on the same
// clean, unchanged tree returns a pass without invoking the test command
// again.
func TestVerifier_RunTests_CachesGreenTreeHash(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)

	result1, _ := v.RunTests(context.Background(), dir, nil)
	if !result1.Passed {
		t.Fatalf("expected first run to pass, got: %+v", result1)
	}
	result2, _ := v.RunTests(context.Background(), dir, nil)
	if !result2.Passed {
		t.Fatalf("expected second (cached) run to pass, got: %+v", result2)
	}

	if got := countLines(t, counterFile); got != 1 {
		t.Fatalf("expected the test command to run exactly once across both calls, got %d invocations", got)
	}
}

// A cache hit emits a distinct "Tests cached: tree <hash> already green" log
// line so log-based timing audits can distinguish hits from real runs.
func TestVerifier_RunTests_CacheHit_EmitsDistinctLogLine(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	var buf bytes.Buffer
	v := New(Config{}, logging.NewWithWriter(&buf), nil, nil)

	v.RunTests(context.Background(), dir, nil)
	buf.Reset()
	v.RunTests(context.Background(), dir, nil)

	if !strings.Contains(buf.String(), "Tests cached: tree") {
		t.Errorf("expected a distinct cache-hit log line, got: %s", buf.String())
	}
}

// A commit that changes the tree between calls invalidates the cache — the
// test command runs for real again.
func TestVerifier_RunTests_TreeChanged_RunsAgain(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)
	v.RunTests(context.Background(), dir, nil)

	if err := os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("data"), 0o644); err != nil {
		t.Fatalf("write extra.txt: %v", err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "second commit")

	v.RunTests(context.Background(), dir, nil)

	if got := countLines(t, counterFile); got != 2 {
		t.Fatalf("expected 2 real invocations after the tree changed, got %d", got)
	}
}

// An uncommitted change (dirty worktree) invalidates the cache even though
// HEAD^{tree} is unchanged — the test command runs for real again.
func TestVerifier_RunTests_DirtyWorktree_RunsAgain(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)
	v.RunTests(context.Background(), dir, nil)

	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("data"), 0o644); err != nil {
		t.Fatalf("write untracked.txt: %v", err)
	}

	v.RunTests(context.Background(), dir, nil)

	if got := countLines(t, counterFile); got != 2 {
		t.Fatalf("expected 2 real invocations when the worktree is dirty, got %d", got)
	}
}

// A git status failure (e.g. a concurrent process holding .git/index.lock)
// must never be read as a clean worktree. Corrupting .git/index breaks
// `git status --porcelain` while leaving `git rev-parse HEAD^{tree}`
// unaffected, so the tree hash still matches the cached green tree — the
// cache must still miss and the test command must run again.
func TestVerifier_RunTests_WorktreeCleanCheckErrors_TreeMatches_RunsAgain(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)
	result1, _ := v.RunTests(context.Background(), dir, nil)
	if !result1.Passed {
		t.Fatalf("expected first run to pass, got: %+v", result1)
	}

	if err := os.WriteFile(filepath.Join(dir, ".git", "index"), []byte("garbage not an index"), 0o644); err != nil {
		t.Fatalf("corrupt .git/index: %v", err)
	}

	result2, _ := v.RunTests(context.Background(), dir, nil)
	if !result2.Passed {
		t.Fatalf("expected second run to still pass (test command re-run for real), got: %+v", result2)
	}
	if strings.Contains(result2.Reason, "cached") {
		t.Errorf("expected a real re-run, not a cache hit, got reason: %q", result2.Reason)
	}
	if got := countLines(t, counterFile); got != 2 {
		t.Fatalf("expected 2 real invocations — a git status error must never read as clean, got %d", got)
	}
}

// A failing run must not populate the cache — the immediately following
// RunTests call executes the suite for real, not a cached failure.
func TestVerifier_RunTests_FailingRun_DoesNotCache(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	makefile := fmt.Sprintf("ralph-verify:\n\t@echo run >> %s\n\t@exit 1\n", counterFile)
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(makefile), 0o644); err != nil {
		t.Fatalf("write Makefile: %v", err)
	}
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)

	result1, _ := v.RunTests(context.Background(), dir, nil)
	if result1.Passed {
		t.Fatal("expected first run to fail")
	}
	result2, _ := v.RunTests(context.Background(), dir, nil)
	if result2.Passed {
		t.Fatal("expected second run to fail for real too — a failing run must not populate the cache")
	}

	if got := countLines(t, counterFile); got != 2 {
		t.Fatalf("expected 2 real invocations — a failing run must not populate the cache, got %d", got)
	}
}

// The cache key is the tree hash, not the commit SHA: an empty commit
// (new SHA, identical tree) still hits the cache.
func TestVerifier_RunTests_CacheKeyIsTreeHashNotCommitSHA(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)
	v.RunTests(context.Background(), dir, nil)

	firstSHA := headSHA(t, dir)
	gitRun(t, dir, "commit", "--allow-empty", "-m", "empty commit, same tree")
	secondSHA := headSHA(t, dir)
	if firstSHA == secondSHA {
		t.Fatal("expected the empty commit to produce a new commit SHA")
	}

	result2, _ := v.RunTests(context.Background(), dir, nil)
	if !result2.Passed {
		t.Fatalf("expected a cache hit despite the new commit SHA (same tree), got: %+v", result2)
	}
	if got := countLines(t, counterFile); got != 1 {
		t.Fatalf("expected exactly 1 real invocation — tree hash unchanged despite the new commit SHA, got %d", got)
	}
}

// RunBaselineTests writes the green-tree cache on a passing run, so a
// subsequent RunTests call on the same unchanged, clean tree is a cache hit.
func TestVerifier_RunBaselineTests_GreenRun_WritesCache(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)
	v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})

	result, _ := v.RunTests(context.Background(), dir, nil)
	if !result.Passed {
		t.Fatalf("expected a cache hit after a green RunBaselineTests run, got: %+v", result)
	}
	if got := countLines(t, counterFile); got != 1 {
		t.Fatalf("expected exactly 1 real invocation (from RunBaselineTests) — RunTests should have hit the cache, got %d", got)
	}
}

// RunBaselineTests itself must check the green-tree cache on entry, not
// just write it: a prior green run (via RunTests or RunBaselineTests) on
// the same unchanged, clean tree means the next RunBaselineTests call is
// a cache hit — the baseline test command must not run again.
func TestVerifier_RunBaselineTests_CacheHit_SkipsRealRun(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)

	first := v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})
	if !first.TestResult.Passed {
		t.Fatalf("expected first run to pass, got: %+v", first.TestResult)
	}

	second := v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})
	if !second.TestResult.Passed {
		t.Fatalf("expected second (cached) run to report passed, got: %+v", second.TestResult)
	}

	if got := countLines(t, counterFile); got != 1 {
		t.Fatalf("expected exactly 1 real invocation across both RunBaselineTests calls, got %d", got)
	}
}

// A commit that changes the tree between two RunBaselineTests calls
// invalidates the cache — e.g. the base branch moved between loop
// iterations — so the baseline test command runs for real again rather
// than trusting a stale cache entry.
func TestVerifier_RunBaselineTests_TreeChanged_RunsAgain(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)
	v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})

	if err := os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("data"), 0o644); err != nil {
		t.Fatalf("write extra.txt: %v", err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "second commit")

	second := v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})
	if !second.TestResult.Passed {
		t.Fatalf("expected second run to pass, got: %+v", second.TestResult)
	}

	if got := countLines(t, counterFile); got != 2 {
		t.Fatalf("expected 2 real invocations after the tree changed, got %d", got)
	}
}

// A cache hit inside RunBaselineTests emits the same distinct "Tests
// cached: tree <hash> already green" log line RunTests uses, so log-based
// timing audits can identify a skipped baseline run the same way.
func TestVerifier_RunBaselineTests_CacheHit_EmitsDistinctLogLine(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	var buf bytes.Buffer
	v := New(Config{}, logging.NewWithWriter(&buf), nil, nil)

	v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})
	buf.Reset()
	v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})

	if !strings.Contains(buf.String(), "Tests cached: tree") {
		t.Errorf("expected a distinct cache-hit log line, got: %s", buf.String())
	}
}

// SeedGreenCache lets a freshly constructed Verifier (simulating a new loop
// process) start with a cache hit when the persisted dir/tree from a prior
// session's state.json matches the current worktree — without any real run
// happening in this process instance.
func TestVerifier_SeedGreenCache_EnablesHitWithoutPriorRunInThisInstance(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	// Prime the tree hash using a throwaway verifier instance — this stands
	// in for a value read out of state.json.
	tree := treeHashForTest(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)
	v.SeedGreenCache(dir, tree)

	result, _ := v.RunTests(context.Background(), dir, nil)
	if !result.Passed {
		t.Fatalf("expected a cache hit from the seeded cache, got: %+v", result)
	}
	if got := countLines(t, counterFile); got != 0 {
		t.Fatalf("expected zero real invocations — the seeded cache should have been used, got %d", got)
	}
}

// GreenCache exposes the current in-memory cache (dir, tree) after a green
// run so the loop can persist it to state.json.
func TestVerifier_GreenCache_ReturnsDirAndTreeAfterGreenRun(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "counter.txt")
	writeCountingMakefile(t, dir, counterFile)
	initGitRepoForCache(t, dir)

	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)

	if gotDir, gotTree := v.GreenCache(); gotDir != "" || gotTree != "" {
		t.Fatalf("expected empty cache before any run, got dir=%q tree=%q", gotDir, gotTree)
	}

	v.RunTests(context.Background(), dir, nil)

	gotDir, gotTree := v.GreenCache()
	if gotDir != dir {
		t.Errorf("GreenCache dir = %q, want %q", gotDir, dir)
	}
	wantTree := treeHashForTest(t, dir)
	if gotTree != wantTree {
		t.Errorf("GreenCache tree = %q, want %q", gotTree, wantTree)
	}
}

// treeHashForTest returns the current HEAD^{tree} hash for dir, used to
// build expectations without importing internal/git (would cycle).
func treeHashForTest(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "rev-parse", "HEAD^{tree}")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-parse HEAD^{tree}: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// RunBaselineTests must route test execution through the same runTestSuite
// path RunTests uses, so a baseline run longer than HeartbeatInterval emits
// the same "Tests still running..." heartbeat lines as the post-agent/
// pre-push path — instead of going silent for the whole run.
func TestVerifier_RunBaselineTests_EmitsHeartbeat(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\t@sleep 0.3\n"), 0o644)

	origInterval := HeartbeatInterval
	HeartbeatInterval = 100 * time.Millisecond
	defer func() { HeartbeatInterval = origInterval }()

	var buf bytes.Buffer
	v := New(Config{}, logging.NewWithWriter(&buf), nil, nil)

	result := v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})

	if !result.TestResult.Passed {
		t.Fatalf("expected the slow test run to pass, got: %+v", result.TestResult)
	}
	if !strings.Contains(buf.String(), "Verify command still running") {
		t.Errorf("expected a heartbeat line during a slow baseline run, got: %s", buf.String())
	}
}

// The verifier is told the orchestrator's test outcome instead of running the
// test command itself: each TestOutcome selects its own status fragment, and
// both the diff-review and no-code-needed prompts carry it. A zero outcome is
// reported as not run, never as passed.
func TestVerifier_LLMVerify_TestOutcomeSelectsFragment(t *testing.T) {
	cases := map[verify.TestOutcome]string{
		verify.TestsPassed:           "status-verify-tests-passed.md",
		verify.TestsFailed:           "status-verify-tests-failed.md",
		verify.TestsSkippedNoCommand: "status-verify-tests-skipped.md",
		verify.TestsNotRun:           "status-verify-tests-not-run.md",
		"":                           "status-verify-tests-not-run.md",
	}
	promptsDir := t.TempDir()
	for _, name := range []string{"verify-review.md", "verify-no-code-needed.md"} {
		if err := os.WriteFile(filepath.Join(promptsDir, name), []byte("OUTCOME={{TEST_OUTCOME}}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, fragment := range cases {
		if err := os.WriteFile(filepath.Join(promptsDir, fragment), []byte("FRAGMENT:"+fragment+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for outcome, fragment := range cases {
		for _, noCode := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/noCodeNeeded=%v", outcome, noCode), func(t *testing.T) {
				q := newStubQuerier()
				v := newTestVerifierWithPrompts(t, promptsDir, q)
				v.LLMVerify(LLMVerifyOpts{
					Ctx:          context.Background(),
					Diff:         "+ some diff",
					NoCodeNeeded: noCode,
					TestOutcome:  outcome,
				})
				if want := "OUTCOME=FRAGMENT:" + fragment; q.LastPrompt() != want {
					t.Errorf("prompt = %q, want %q", q.LastPrompt(), want)
				}
			})
		}
	}
}

// A verify command can spend minutes compiling before any test runs. The
// heartbeat repeats the command's latest output line, so the log shows which
// step a long run is on instead of reading as slow tests.
func TestVerifier_HeartbeatNamesLatestOutputLine(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("ralph-verify:\n\t@echo '== swift test'\n\t@sleep 0.3\n"), 0o644)

	origInterval := HeartbeatInterval
	HeartbeatInterval = 100 * time.Millisecond
	defer func() { HeartbeatInterval = origInterval }()

	var buf bytes.Buffer
	v := New(Config{}, logging.NewWithWriter(&buf), nil, nil)

	result, _ := v.RunTests(context.Background(), dir, nil)

	if !result.Passed {
		t.Fatalf("expected the verify command to pass, got: %+v", result)
	}
	if !strings.Contains(buf.String(), "last output: == swift test") {
		t.Errorf("expected a heartbeat naming the latest output line, got: %s", buf.String())
	}
}

// A compiler can print a single line thousands of characters long; the
// heartbeat keeps only the start of it.
func TestLatestOutputSuffix_TruncatesLongLines(t *testing.T) {
	got := latestOutputSuffix(strings.Repeat("x", 500))
	if n := len([]rune(strings.TrimPrefix(got, " — last output: "))); n != latestOutputMaxLen+1 {
		t.Errorf("suffix kept %d runes, want %d plus an ellipsis", n, latestOutputMaxLen)
	}
	if latestOutputSuffix("") != "" {
		t.Error("no output yet must add no suffix")
	}
}
