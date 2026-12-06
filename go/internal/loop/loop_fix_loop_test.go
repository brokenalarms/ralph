package loop

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/verifier"
	"github.com/brokenalarms/ralph/internal/verify"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// stubFixCheck is a test-only fixCheck: it returns the next outcome from a
// fixed sequence (repeating the last entry once exhausted) and records how
// many times evaluate was called.
type stubFixCheck struct {
	calls    *int
	outcomes []checkOutcome
}

func (s stubFixCheck) name() string { return "stub" }

func (s stubFixCheck) evaluate(context.Context) checkOutcome {
	i := *s.calls
	*s.calls++
	if i < len(s.outcomes) {
		return s.outcomes[i]
	}
	return s.outcomes[len(s.outcomes)-1]
}

// sequencedRunnerConfig configures a runner double that plays back agent
// runs: the iteration runner, or the runners the verifier creates for fix
// agents and resumed iteration sessions. Results are played back one per run
// in order, the last repeating; with none, every run completes. Every
// RunConfig a runner receives is appended to Runs.
type sequencedRunnerConfig struct {
	Results []claude.Result
	Runs    *[]claude.RunConfig
}

// newStubFixRunners returns the verifier runner factory for cfg. All runners
// it creates share one playback position, since the verifier builds a fresh
// runner per fix-agent run.
func newStubFixRunners(cfg sequencedRunnerConfig) verifier.RunnerFactoryFunc {
	shared := newSequencedRunner(cfg)
	return func() verifier.Runner { return shared }
}

func newSequencedRunner(cfg sequencedRunnerConfig) *sequencedRunner {
	return &sequencedRunner{cfg: cfg}
}

type sequencedRunner struct {
	cfg  sequencedRunnerConfig
	next int
}

// Run plays back the next result. Like the real runner, a completed run is
// handed to the caller's OnComplete verification, which decides whether the
// completion stands.
func (s *sequencedRunner) Run(cfg claude.RunConfig) (claude.Result, error) {
	if s.cfg.Runs != nil {
		*s.cfg.Runs = append(*s.cfg.Runs, cfg)
	}
	if len(s.cfg.Results) == 0 {
		return claude.Result{Completed: true}, nil
	}
	i := min(s.next, len(s.cfg.Results)-1)
	s.next++
	result := s.cfg.Results[i]
	if result.Completed && cfg.OnComplete != nil {
		result.OnCompleteUsed = true
		accepted := cfg.OnComplete(claude.Completion{Outcome: claude.OutcomeChanged, Summary: result.Summary, SessionID: result.SessionID})
		result.Completed = accepted
		result.VerificationFailed = !accepted
	}
	return result, nil
}

func (s *sequencedRunner) StopStreaming() {}

func (s *sequencedRunner) InjectMessage(_ string) error { return nil }

const (
	fixLoopTestWorkingModel = verify.ModelSonnet
	fixLoopTestFixModel     = verify.ModelOpus
)

// newFixLoopTestLoop builds a minimal Loop wired with a stub git module and
// a verifier whose fix-agent and resumed-session runs are played back and
// recorded per fixRunners.
func newFixLoopTestLoop(t *testing.T, gitCfg git.StubRepoConfig, fixRunners sequencedRunnerConfig) *Loop {
	t.Helper()
	dir, st := setupTestDir(t)
	ralphDir := filepath.Join(dir, ".ralph")
	promptsDir := filepath.Join(dir, "prompts")
	createPromptTemplates(t, promptsDir)

	gitCfg.ProjectDir = dir
	gitCfg.WorkDir = dir
	gm := git.NewStub(gitCfg)
	logger := logging.NewWithWriter(io.Discard)
	backend := &testutil.StubBackend{Remaining: 1, Total: 1}
	cfg := Config{
		Dirs:          workctx.WorkContext{ProjectDir: dir, WorkDir: dir, RalphDir: ralphDir, PromptsDir: promptsDir},
		MaxIterations: 1,
		CallsPerHour:  80,
		WorkingModel:  fixLoopTestWorkingModel,
		FixModel:      fixLoopTestFixModel,
	}
	return New(cfg, Modules{
		State:       st,
		Git:         gm,
		TaskBackend: backend,
		Logger:      logger,
		Verifier: newTestVerifier(t, cfg, logger, verifierTestStubs{
			newRunner: newStubFixRunners(fixRunners),
		}),
	})
}

// Proves the baked-in per-attempt movement guard: when plan.signalTimeHead
// is no longer an ancestor of HEAD (worktree reset between attempts),
// runFixLoop aborts as an infrastructure error without ever evaluating a
// check or spawning a fix agent, and reports no skip reason so the task is
// not skipped — it retries on the next iteration instead.
func TestRunFixLoop_MovementGuard_AbortsWithoutEvaluatingOrSpawning(t *testing.T) {
	var runs []claude.RunConfig
	l := newFixLoopTestLoop(t, git.StubRepoConfig{CommitDroppedFromBranch: true}, sequencedRunnerConfig{Runs: &runs})

	evalCalls := 0
	passed, skipReason := l.runFixLoop(context.Background(), fixPlan{
		checks:          []fixCheck{stubFixCheck{calls: &evalCalls, outcomes: []checkOutcome{{Passed: false, Failure: "boom"}}}},
		spawnTemplate:   "verify-tests.md",
		maxAttempts:     3,
		exhaustedFormat: "still failing after %d attempts: %s",
		signalTimeHead:  "signal-sha",
		logDomain:       logging.Test,
	})

	if passed {
		t.Error("expected runFixLoop to fail when the movement guard trips")
	}
	if skipReason != "" {
		t.Errorf("movement-guard abort must not produce a skip reason, got %q", skipReason)
	}
	if evalCalls != 0 {
		t.Errorf("expected checks never evaluated once the guard trips, got %d calls", evalCalls)
	}
	if len(runs) != 0 {
		t.Errorf("expected no fix agent spawned once the guard trips, got %d spawns", len(runs))
	}
}

// Proves runFixLoop returns success immediately, with no fix-agent spawn,
// when every check already passes.
func TestRunFixLoop_ChecksPass_NoSpawn(t *testing.T) {
	var runs []claude.RunConfig
	l := newFixLoopTestLoop(t, git.StubRepoConfig{}, sequencedRunnerConfig{Runs: &runs})

	evalCalls := 0
	passed, skipReason := l.runFixLoop(context.Background(), fixPlan{
		checks:          []fixCheck{stubFixCheck{calls: &evalCalls, outcomes: []checkOutcome{{Passed: true}}}},
		spawnTemplate:   "verify-tests.md",
		maxAttempts:     3,
		exhaustedFormat: "still failing after %d attempts: %s",
		logDomain:       logging.Test,
	})

	if !passed {
		t.Errorf("expected runFixLoop to pass when checks already pass, got skipReason=%q", skipReason)
	}
	if len(runs) != 0 {
		t.Errorf("expected no fix agent spawned when checks already pass, got %d spawns", len(runs))
	}
	if evalCalls != 1 {
		t.Errorf("expected exactly one evaluation, got %d", evalCalls)
	}
}

// Proves runFixLoop spawns exactly maxAttempts fix agents before giving up,
// and formats the returned skip reason from plan.exhaustedFormat. The plan
// carries no session to resume (as for post-ship fix flows), so every attempt
// is a cold fix agent on the fix model.
func TestRunFixLoop_ExhaustsAttempts_ReturnsFormattedSkipReason(t *testing.T) {
	var runs []claude.RunConfig
	l := newFixLoopTestLoop(t, git.StubRepoConfig{}, sequencedRunnerConfig{Runs: &runs})

	evalCalls := 0
	passed, skipReason := l.runFixLoop(context.Background(), fixPlan{
		checks:          []fixCheck{stubFixCheck{calls: &evalCalls, outcomes: []checkOutcome{{Passed: false, Failure: "still broken"}}}},
		spawnTemplate:   "verify-tests.md",
		maxAttempts:     2,
		exhaustedFormat: "still failing after %d attempts: %s",
		logDomain:       logging.Test,
	})

	if passed {
		t.Error("expected runFixLoop to fail once attempts are exhausted")
	}
	want := "still failing after 2 attempts: still broken"
	if skipReason != want {
		t.Errorf("expected skip reason %q, got %q", want, skipReason)
	}
	if len(runs) != 2 {
		t.Fatalf("expected 2 fix agent spawns, got %d", len(runs))
	}
	for i, run := range runs {
		if run.ResumeSessionID != "" || run.Model != fixLoopTestFixModel {
			t.Errorf("run %d: a plan with no session must use the cold fix agent on %s, got model %q resume %q", i+1, fixLoopTestFixModel, run.Model, run.ResumeSessionID)
		}
	}
}
