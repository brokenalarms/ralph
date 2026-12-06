package loop

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/tasks"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// Proves: a run stopped by the max_budget_usd spend cap skips the task with
// budget_exhausted and is not released for retry — the cap is deterministic,
// so a retry would only spend the cap again.
func TestHandleRunResult_BudgetExhaustedSkipsWithoutRetry(t *testing.T) {
	l, _ := newHandleRunResultLoop(t, onlineStubConnectivity())
	l.cfg.MaxBudgetUSD = 2.5

	backend := &testutil.StubBackend{}
	l.taskBackend = backend

	action := handleRunResultCall(l, context.Background(), claude.Result{BudgetExhausted: true}, nil,
		"task-budget", "Expensive task", "abc123", 1)

	if action != actionSkip {
		t.Fatalf("expected actionSkip, got %d", action)
	}
	if backend.SkippedTask != "task-budget" {
		t.Errorf("expected task-budget skipped, got %q", backend.SkippedTask)
	}
	if backend.SkipReason != string(tasks.SkipBudgetExhausted) {
		t.Errorf("expected skip reason %q, got %q", tasks.SkipBudgetExhausted, backend.SkipReason)
	}
	if backend.ReopenedTask != "" {
		t.Errorf("budget-exhausted task must not be released for retry, got reopen of %q", backend.ReopenedTask)
	}
}

// Proves: a second budget-exhausted skip in the same streak halts the loop
// app-wide, as compaction does, instead of burning the cap on task after task.
func TestHandleRunResult_BudgetExhaustedSecondTaskHaltsAppWide(t *testing.T) {
	l, _ := newHandleRunResultLoop(t, onlineStubConnectivity())

	backend := &testutil.MutableBackend{StubBackend: testutil.StubBackend{}}
	l.taskBackend = backend

	actionA := handleRunResultCall(l, context.Background(), claude.Result{BudgetExhausted: true}, nil,
		"task-a", "Task A", "abc123", 1)
	if actionA != actionSkip {
		t.Fatalf("task A: expected actionSkip, got %d", actionA)
	}

	actionB := handleRunResultCall(l, context.Background(), claude.Result{BudgetExhausted: true}, nil,
		"task-b", "Task B", "abc123", 1)
	if actionB != actionDone {
		t.Fatalf("task B: expected actionDone (app-wide halt), got %d", actionB)
	}

	status, _ := l.state.Read("status")
	if status != "halted_app_wide:"+string(tasks.SkipBudgetExhausted) {
		t.Errorf("expected status halted_app_wide:%s, got %q", tasks.SkipBudgetExhausted, status)
	}
}

// Proves: through the full loop, a budget-exhausted task is skipped with
// budget_exhausted after its first agent run — no retry run starts for it.
// The stub backend keeps offering the same ID after a skip (a real backend
// would not), so the test ends the loop once the skip is recorded.
func TestLoop_BudgetExhaustedTaskRunsOnce(t *testing.T) {
	dir, st := setupTestDir(t)
	ralphDir := filepath.Join(dir, ".ralph")
	promptsDir := filepath.Join(dir, "prompts")
	createPromptTemplates(t, promptsDir)

	backend := &testutil.TrackingBackend{}
	backend.Remaining = 1
	backend.Total = 1
	backend.NextID = "task-budget"
	backend.NextTask = "Task that exhausts the spend cap"

	runsBeforeSkip := 0
	runner := &stubRunner{
		onRun: func() {
			backend.SkipMu.Lock()
			skipped := len(backend.SkippedIDs) > 0
			backend.SkipMu.Unlock()
			if skipped {
				backend.Lock()
				backend.Remaining = 0
				backend.Unlock()
				return
			}
			runsBeforeSkip++
		},
		result: claude.Result{BudgetExhausted: true},
	}

	gm := git.NewStub(git.StubRepoConfig{
		ProjectDir: dir,
		WorkDir:    dir,
		RemoteURL:  "https://github.com/owner/repo.git",
	})

	logger := logging.NewWithWriter(io.Discard)
	cfg := Config{
		Dirs: workctx.WorkContext{
			ProjectDir: dir,
			WorkDir:    dir,
			RalphDir:   ralphDir,
			PromptsDir: promptsDir,
		},
		MaxIterations: 3,
		CallsPerHour:  80,
		MaxBudgetUSD:  1,
	}
	l := New(cfg, Modules{
		State:        st,
		Git:          gm,
		TaskBackend:  backend,
		Logger:       logger,
		Runner:       runner,
		Verifier:     newTestVerifier(t, cfg, logger),
		Connectivity: onlineStubConnectivity(),
		VerifyHook:   passingVerifyHook(),
	})

	if err := l.Run(context.Background()); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if runsBeforeSkip != 1 {
		t.Errorf("expected exactly one agent run before the budget-exhausted skip, got %d", runsBeforeSkip)
	}
	backend.SkipMu.Lock()
	defer backend.SkipMu.Unlock()
	if len(backend.SkippedIDs) == 0 || backend.SkippedIDs[0] != "task-budget" {
		t.Fatalf("expected task-budget skipped, got %v", backend.SkippedIDs)
	}
	if backend.SkipReasons[0] != string(tasks.SkipBudgetExhausted) {
		t.Errorf("expected skip reason %q, got %q", tasks.SkipBudgetExhausted, backend.SkipReasons[0])
	}
}
