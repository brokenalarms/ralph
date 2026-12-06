package loop

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/workctx"
)

const (
	interruptTestSession  = "sess-interrupted"
	interruptTestTaskID   = "ralph-intr"
	resumeFixtureMarker   = "resume-interrupted-fixture"
	interruptTestTemplate = resumeFixtureMarker + " reason={{INTERRUPT_REASON}} context={{TASK_CONTEXT}}"
)

var interruptTestTask = taskContext{id: interruptTestTaskID, title: "Fix login"}

// interruptReasonFragments are the per-reason fragment files the fixture
// prompts directory provides; each fixture's content names its own file, so a
// rendered prompt shows which fragment was selected.
var interruptReasonFragments = []string{"resume-interrupted-feedback.md", "resume-interrupted-usage-limit.md"}

func fragmentFixture(file string) string { return "fragment-from-" + file }

func writeInterruptTemplates(t *testing.T, promptsDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(promptsDir, "resume-interrupted.md"), []byte(interruptTestTemplate), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, file := range interruptReasonFragments {
		if err := os.WriteFile(filepath.Join(promptsDir, file), []byte(fragmentFixture(file)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// newInterruptResumeLoop builds a Loop whose iteration runner plays back
// results in order and records every RunConfig into the returned slice.
func newInterruptResumeLoop(t *testing.T, backend *testutil.MutableBackend, results []claude.Result) (*Loop, *[]claude.RunConfig) {
	t.Helper()
	dir, st := setupTestDir(t)
	ralphDir := filepath.Join(dir, ".ralph")
	promptsDir := filepath.Join(dir, "prompts")
	createPromptTemplates(t, promptsDir)
	writeInterruptTemplates(t, promptsDir)

	cfg := Config{
		Dirs:          workctx.WorkContext{ProjectDir: dir, WorkDir: dir, RalphDir: ralphDir, PromptsDir: promptsDir},
		MaxIterations: 1,
		CallsPerHour:  80,
	}
	logger := logging.NewWithWriter(io.Discard)
	l := New(cfg, Modules{
		State:        st,
		Git:          git.NewStub(git.StubRepoConfig{ProjectDir: dir, WorkDir: dir}),
		TaskBackend:  backend,
		Logger:       logger,
		Verifier:     newTestVerifier(t, cfg, logger),
		Connectivity: onlineStubConnectivity(),
		VerifyHook:   passingVerifyHook(),
	})
	runs := &[]claude.RunConfig{}
	l.runner = newSequencedRunner(sequencedRunnerConfig{Results: results, Runs: runs})
	return l, runs
}

func interruptTestBackend() *testutil.MutableBackend {
	return &testutil.MutableBackend{
		StubBackend: testutil.StubBackend{
			Remaining:    1,
			Total:        1,
			NextTask:     interruptTestTask.title,
			NextID:       interruptTestTaskID,
			BackendLabel: "beads",
			FullContext:  "issue context before the interruption",
		},
	}
}

func isResumedRun(run claude.RunConfig) bool {
	return run.ResumeSessionID != "" || strings.Contains(run.Prompt, resumeFixtureMarker)
}

// When ralph itself interrupts a healthy iteration — the user sent feedback,
// or a usage limit paused it — the next run of that task continues the killed
// session instead of starting a new agent that has lost the context. The
// resumed session is told about the interruption and given the issue as it
// stands now, which is where the user's feedback lives. Each reason explains
// itself through its own prompt fragment, interpolated into the message.
func TestRunAgent_InterruptedIterationResumesItsSession(t *testing.T) {
	interruptions := []struct {
		name     string
		result   claude.Result
		fragment string
	}{
		{name: "user feedback", result: claude.Result{FeedbackKill: true, SessionID: interruptTestSession}, fragment: "resume-interrupted-feedback.md"},
		{name: "usage limit", result: claude.Result{RateLimited: true, ResetAt: time.Now().Add(-time.Second), SessionID: interruptTestSession}, fragment: "resume-interrupted-usage-limit.md"},
	}
	for _, tc := range interruptions {
		t.Run(tc.name, func(t *testing.T) {
			backend := interruptTestBackend()
			l, runs := newInterruptResumeLoop(t, backend, []claude.Result{tc.result, {}})

			if got := l.runAgent(context.Background(), interruptTestTask, 1); got.action != actionRetry {
				t.Fatalf("interrupted run must be retried, got action %d", got.action)
			}
			backend.Lock()
			backend.FullContext = "issue context with the user's note added"
			backend.Unlock()
			l.runAgent(context.Background(), interruptTestTask, 1)

			if len(*runs) != 2 {
				t.Fatalf("expected the interrupted run and its retry, got %d runs", len(*runs))
			}
			first, resumed := (*runs)[0], (*runs)[1]
			if isResumedRun(first) {
				t.Errorf("the first run of a task must start cold, got resume %q", first.ResumeSessionID)
			}
			if resumed.ResumeSessionID != interruptTestSession {
				t.Errorf("retry must resume session %q, got %q", interruptTestSession, resumed.ResumeSessionID)
			}
			if !strings.Contains(resumed.Prompt, resumeFixtureMarker) {
				t.Errorf("retry must be sent the resume-interrupted message, got prompt %q", resumed.Prompt)
			}
			if want := "reason=" + fragmentFixture(tc.fragment) + " "; !strings.Contains(resumed.Prompt, want) {
				t.Errorf("resumed message must interpolate the %s fragment, got prompt %q", tc.fragment, resumed.Prompt)
			}
			if !strings.Contains(resumed.Prompt, "issue context with the user's note added") {
				t.Errorf("resumed session must be given the issue's current context, got prompt %q", resumed.Prompt)
			}
		})
	}
}

// Only an interruption of a healthy agent is resumed. A session ralph gave up
// on (idle or wall-clock timeout, context-window overflow) or that ended
// without a completion is suspect, so the next run starts cold — even when
// that run was itself a resumed one.
func TestRunAgent_SuspectSessionIsNotResumed(t *testing.T) {
	suspects := []struct {
		name   string
		result claude.Result
	}{
		{name: "idle timeout", result: claude.Result{IdleTimeout: true, SessionID: interruptTestSession}},
		{name: "wall-clock timeout", result: claude.Result{WallClockTimeout: true, SessionID: interruptTestSession}},
		{name: "context window exceeded", result: claude.Result{Compacted: true, SessionID: interruptTestSession}},
		{name: "exit without completion", result: claude.Result{SessionID: interruptTestSession}},
	}
	for _, tc := range suspects {
		t.Run(tc.name, func(t *testing.T) {
			l, runs := newInterruptResumeLoop(t, interruptTestBackend(), []claude.Result{
				{FeedbackKill: true, SessionID: interruptTestSession},
				tc.result,
				{},
			})

			for range 3 {
				l.runAgent(context.Background(), interruptTestTask, 1)
			}

			if len(*runs) != 3 {
				t.Fatalf("expected 3 runs, got %d", len(*runs))
			}
			if (*runs)[1].ResumeSessionID != interruptTestSession {
				t.Fatalf("run after the feedback kill must resume %q, got %q", interruptTestSession, (*runs)[1].ResumeSessionID)
			}
			if after := (*runs)[2]; isResumedRun(after) {
				t.Errorf("run after %s must start cold, got resume %q prompt %q", tc.name, after.ResumeSessionID, after.Prompt)
			}
		})
	}
}

// A session belongs to the task it was working on. When the loop moves to a
// different task after an interruption, that task's agent starts cold rather
// than inheriting another task's conversation.
func TestRunAgent_InterruptedSessionIsNotCarriedToAnotherTask(t *testing.T) {
	l, runs := newInterruptResumeLoop(t, interruptTestBackend(), []claude.Result{
		{FeedbackKill: true, SessionID: interruptTestSession},
		{},
	})

	l.runAgent(context.Background(), interruptTestTask, 1)
	l.runAgent(context.Background(), taskContext{id: "ralph-other", title: "Other task"}, 2)

	if len(*runs) != 2 {
		t.Fatalf("expected one run per task, got %d", len(*runs))
	}
	if other := (*runs)[1]; isResumedRun(other) {
		t.Errorf("a different task must start cold, got resume %q prompt %q", other.ResumeSessionID, other.Prompt)
	}
}

// When Claude cannot resume the killed session, nothing was attempted: the
// iteration is run again cold straight away, and the failed resume neither
// shows up as an attempt in the task's history nor counts toward the
// failed-start cap that parks a task.
func TestRunAgent_FailedResumeFallsBackToColdRunInSamePass(t *testing.T) {
	backend := interruptTestBackend()
	l, runs := newInterruptResumeLoop(t, backend, []claude.Result{
		{FeedbackKill: true, SessionID: interruptTestSession},
		{ResumeFailed: true},
		{FeedbackKill: true},
		{},
	})

	l.runAgent(context.Background(), interruptTestTask, 1)
	l.runAgent(context.Background(), interruptTestTask, 1)

	if len(*runs) != 3 {
		t.Fatalf("expected the kill, the failed resume and a cold re-run in the same pass, got %d runs", len(*runs))
	}
	if (*runs)[1].ResumeSessionID != interruptTestSession {
		t.Fatalf("second run must attempt to resume %q, got %q", interruptTestSession, (*runs)[1].ResumeSessionID)
	}
	if cold := (*runs)[2]; isResumedRun(cold) {
		t.Errorf("fallback must be a cold run, got resume %q prompt %q", cold.ResumeSessionID, cold.Prompt)
	}
	if got := len(l.taskAttempts); got != 2 {
		t.Errorf("expected one attempt per feedback kill and none for the failed resume, got %d: %+v", got, l.taskAttempts)
	}
	if count, _ := backend.GetMetadata(interruptTestTaskID, "failed_starts"); count != "" {
		t.Errorf("a failed resume must not count as a failed start, got failed_starts=%q", count)
	}

	l.runAgent(context.Background(), interruptTestTask, 1)
	if next := (*runs)[3]; isResumedRun(next) {
		t.Errorf("the unresumable session must be forgotten, got resume %q", next.ResumeSessionID)
	}
}

// End-to-end ordering of a feedback restart, with a real agent process: the
// agent starts, the user sends feedback, ralph kills the agent, the same
// session is resumed, the resumed session completes, and only then does
// verification run on the work.
func TestLoop_FeedbackInterruptResumesKilledSessionThenVerifies(t *testing.T) {
	dir, st := setupTestDir(t)
	ralphDir := filepath.Join(dir, ".ralph")
	promptsDir := filepath.Join(dir, "prompts")
	createPromptTemplates(t, promptsDir)
	writeInterruptTemplates(t, promptsDir)

	backend := interruptTestBackend()
	gm := git.NewStub(git.StubRepoConfig{ProjectDir: dir, WorkDir: dir, HeadRev: "before", DiffFullResult: "diff --git a/x b/x"})

	var mu sync.Mutex
	var events []string
	record := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}

	standInAgent := func(cfg claude.RunConfig, raw *os.File, script, event string) *exec.Cmd {
		cmd := exec.Command("sh", "-c", script, event)
		cmd.Dir = cfg.WorkDir
		cmd.Stdout = raw
		cmd.Stderr = raw
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd
	}
	var interrupted *exec.Cmd
	logger := logging.NewWithWriter(io.Discard)
	runner := &claude.Runner{
		Logger: logger,
		CmdFactory: func(cfg claude.RunConfig, raw *os.File) *exec.Cmd {
			if cfg.ResumeSessionID == "" {
				record("agent started")
				interrupted = standInAgent(cfg, raw, `printf '%s\n' "$0"; sleep 30`,
					fmt.Sprintf(`{"type":"system","subtype":"init","session_id":%q}`, interruptTestSession))
				return interrupted
			}
			if interrupted.ProcessState != nil && !interrupted.ProcessState.Success() {
				record("agent killed")
			}
			record("agent resumed " + cfg.ResumeSessionID)
			backend.Lock()
			backend.Completed = 1
			backend.Remaining = 0
			backend.Unlock()
			gm.CommitAll("simulated agent commit")
			return standInAgent(cfg, raw, `printf '%s\n' "$0"`,
				fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"session_id":%q,"structured_output":{"outcome":%q,"summary":"done"}}`, interruptTestSession, claude.OutcomeChanged))
		},
	}

	cfg := Config{
		Dirs:          workctx.WorkContext{ProjectDir: dir, WorkDir: dir, RalphDir: ralphDir, PromptsDir: promptsDir},
		MaxIterations: 2,
		CallsPerHour:  80,
	}
	l := New(cfg, Modules{
		State:       st,
		Git:         gm,
		TaskBackend: backend,
		Logger:      logger,
		Verifier: newTestVerifier(t, cfg, logger, verifierTestStubs{
			querier: &stubQuerier{fn: func(context.Context, string, string, string) (string, error) {
				record("verification")
				return approveVerdict("looks good"), nil
			}},
		}),
		Connectivity: onlineStubConnectivity(),
		Runner:       runner,
	})

	feedbackSent := make(chan struct{})
	go func() {
		defer close(feedbackSent)
		rawLog := logging.ActiveLogPath(ralphDir, "raw")
		testutil.WaitFor(t, 20*time.Second, "the agent's first stream event", func() bool {
			data, _ := os.ReadFile(rawLog)
			return strings.Contains(string(data), interruptTestSession)
		})
		record("feedback arrived")
		if err := os.WriteFile(filepath.Join(ralphDir, "feedback"), nil, 0o644); err != nil {
			t.Error(err)
		}
	}()

	_ = l.Run(context.Background())
	<-feedbackSent

	mu.Lock()
	defer mu.Unlock()
	want := []string{"agent started", "feedback arrived", "agent killed", "agent resumed " + interruptTestSession, "verification"}
	if !slices.Equal(events, want) {
		t.Errorf("lifecycle order = %v, want %v", events, want)
	}
}
