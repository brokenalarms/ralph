package loop

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/workctx"
)

const fixLoopTestSession = "sess-iteration"

// failingCheck is a check that never passes, so a fix loop built on it runs
// every attempt its plan allows.
func failingCheck(evalCalls *int, failure string) []fixCheck {
	return []fixCheck{stubFixCheck{calls: evalCalls, outcomes: []checkOutcome{{Passed: false, Failure: failure}}}}
}

func writeResumeTemplate(t *testing.T, l *Loop) {
	t.Helper()
	path := filepath.Join(l.cfg.Dirs.PromptsDir, "verify-resume.md")
	if err := os.WriteFile(path, []byte("resume-fixture kind={{FAILURE_KIND}} output={{TEST_OUTPUT}}"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// When verification rejects an iteration, the agent that wrote the code gets
// the first chance to repair it: the first fix attempt of the test, compile
// and LLM-verify plans continues the iteration agent's own session, on the
// iteration's model, with the failure as the next message. The second attempt
// is the independent second look — a cold fix agent on the fix model.
func TestRunFixLoop_FirstAttemptResumesIterationSession_SecondIsCold(t *testing.T) {
	pipeline := verifyPipelineInput{
		ctx:        context.Background(),
		nextTask:   "Fix login",
		sessionID:  fixLoopTestSession,
		agentModel: fixLoopTestWorkingModel,
	}
	plans := map[string]func(l *Loop) fixPlan{
		"tests":      func(l *Loop) fixPlan { return l.testFixPlan(pipeline, "ac", 2) },
		"compile":    func(l *Loop) fixPlan { return l.compileFixPlan(pipeline, "ac", 2) },
		"llm verify": func(l *Loop) fixPlan { return l.llmVerifyFixPlan(pipeline, "desc", "ac", 2) },
	}
	for name, build := range plans {
		t.Run(name, func(t *testing.T) {
			var runs []claude.RunConfig
			l := newFixLoopTestLoop(t, git.StubRepoConfig{}, sequencedRunnerConfig{Runs: &runs})
			writeResumeTemplate(t, l)

			evalCalls := 0
			plan := build(l)
			plan.checks = failingCheck(&evalCalls, "assertion failed in login_test")
			l.runFixLoop(context.Background(), plan)

			if len(runs) != 2 {
				t.Fatalf("expected 2 fix runs, got %d", len(runs))
			}
			resumed, cold := runs[0], runs[1]
			if resumed.ResumeSessionID != fixLoopTestSession {
				t.Errorf("first attempt must resume session %q, got %q", fixLoopTestSession, resumed.ResumeSessionID)
			}
			if resumed.Model != fixLoopTestWorkingModel {
				t.Errorf("first attempt must run on the iteration model %q, got %q", fixLoopTestWorkingModel, resumed.Model)
			}
			wantPrompt := "resume-fixture kind=" + plan.spawnDescription + " output=assertion failed in login_test"
			if resumed.Prompt != wantPrompt {
				t.Errorf("first attempt prompt = %q, want the rendered resume template %q", resumed.Prompt, wantPrompt)
			}
			if cold.ResumeSessionID != "" {
				t.Errorf("second attempt must be a cold fix agent, got resume of %q", cold.ResumeSessionID)
			}
			if cold.Model != fixLoopTestFixModel {
				t.Errorf("second attempt must run on the fix model %q, got %q", fixLoopTestFixModel, cold.Model)
			}
			if !strings.Contains(cold.Prompt, "assertion failed in login_test") {
				t.Errorf("cold fix agent prompt must carry the failure output, got %q", cold.Prompt)
			}
		})
	}
}

// A session Claude can no longer resume must not cost the task a fix attempt:
// the cold fix agent runs in its place within the same attempt. With a single
// attempt allowed, both the failed resume and the cold fix agent run before
// the plan is exhausted — the resume did not consume the attempt.
func TestRunFixLoop_FailedResumeFallsBackToColdAgentInSameAttempt(t *testing.T) {
	var runs []claude.RunConfig
	l := newFixLoopTestLoop(t, git.StubRepoConfig{}, sequencedRunnerConfig{
		Results: []claude.Result{{ResumeFailed: true}, {Completed: true}},
		Runs:    &runs,
	})

	evalCalls := 0
	passed, skipReason := l.runFixLoop(context.Background(), fixPlan{
		checks:           failingCheck(&evalCalls, "still broken"),
		spawnTemplate:    "verify-tests.md",
		spawnDescription: "test failures",
		maxAttempts:      1,
		exhaustedFormat:  "still failing after %d attempts: %s",
		logDomain:        logging.Test,
		resumeSessionID:  fixLoopTestSession,
		resumeModel:      fixLoopTestWorkingModel,
	})

	if passed {
		t.Fatal("expected the fix loop to fail: the check never passes")
	}
	if want := "still failing after 1 attempts: still broken"; skipReason != want {
		t.Errorf("skip reason = %q, want %q", skipReason, want)
	}
	if len(runs) != 2 {
		t.Fatalf("expected the failed resume plus one cold fix agent, got %d runs", len(runs))
	}
	if runs[0].ResumeSessionID != fixLoopTestSession {
		t.Errorf("first run must be the resume, got %+v", runs[0])
	}
	if runs[1].ResumeSessionID != "" || runs[1].Model != fixLoopTestFixModel {
		t.Errorf("fallback must be a cold fix agent on %s, got model %q resume %q", fixLoopTestFixModel, runs[1].Model, runs[1].ResumeSessionID)
	}
	if evalCalls != 2 {
		t.Errorf("expected checks evaluated once before and once after the single attempt, got %d", evalCalls)
	}
}

// A resumed session that ran but did not finish its turn is a fix attempt
// that did not complete, exactly like a cold fix agent that exits early: the
// loop stops without a skip reason and no second agent is stacked on top.
func TestRunFixLoop_ResumedSessionNotCompleting_StopsWithoutColdAgent(t *testing.T) {
	var runs []claude.RunConfig
	l := newFixLoopTestLoop(t, git.StubRepoConfig{}, sequencedRunnerConfig{
		Results: []claude.Result{{Completed: false}},
		Runs:    &runs,
	})

	evalCalls := 0
	passed, skipReason := l.runFixLoop(context.Background(), fixPlan{
		checks:           failingCheck(&evalCalls, "still broken"),
		spawnTemplate:    "verify-tests.md",
		spawnDescription: "test failures",
		maxAttempts:      3,
		exhaustedFormat:  "still failing after %d attempts: %s",
		logDomain:        logging.Test,
		resumeSessionID:  fixLoopTestSession,
		resumeModel:      fixLoopTestWorkingModel,
	})

	if passed || skipReason != "" {
		t.Errorf("expected (false, \"\"), got (%v, %q)", passed, skipReason)
	}
	if len(runs) != 1 {
		t.Errorf("expected only the resumed session to run, got %d runs", len(runs))
	}
}

// Fix agents that run after the work has shipped — CI failures, review
// comments, merge conflicts — are always cold: they have no iteration session
// and must never be handed one to resume.
func TestPostShipFixAgents_NeverResumeASession(t *testing.T) {
	flows := map[string]func(l *Loop, workDir, rawLog string){
		"CI": func(l *Loop, workDir, rawLog string) {
			ciErr := &git.CIFailureError{PRNumber: 42, Failures: []git.CICheckResult{{Name: "test / unit", Bucket: "fail"}}}
			l.tryFixCI(context.Background(), ciErr, "Fix login", workDir, rawLog)
		},
		"review": func(l *Loop, workDir, rawLog string) {
			review := &git.AutoReview{Comments: []git.ReviewComment{{Path: "src/foo.go", Line: 42, Body: "Missing nil check"}}}
			l.tryFixReviewComments(context.Background(), "copilot-pull-request-reviewer", review, 42, "Fix login", workDir, rawLog)
		},
		"conflict": func(l *Loop, workDir, rawLog string) {
			l.tryFixConflict(context.Background(), "ralph-abc", "Fix login", workDir, rawLog)
		},
	}
	for name, run := range flows {
		t.Run(name, func(t *testing.T) {
			var runs []claude.RunConfig
			l := newFixLoopTestLoop(t, git.StubRepoConfig{HeadRev: "task-head", HasUncommitted: true}, sequencedRunnerConfig{Runs: &runs})

			run(l, l.cfg.Dirs.WorkDir, filepath.Join(l.cfg.Dirs.RalphDir, "raw.log"))

			if len(runs) != 1 {
				t.Fatalf("expected one fix agent run, got %d", len(runs))
			}
			if runs[0].ResumeSessionID != "" {
				t.Errorf("post-ship fix agent must be cold, got resume of %q", runs[0].ResumeSessionID)
			}
			if runs[0].Model != fixLoopTestFixModel {
				t.Errorf("post-ship fix agent must run on the fix model %q, got %q", fixLoopTestFixModel, runs[0].Model)
			}
		})
	}
}

// End to end through the loop: the iteration agent finishes, verification
// rejects the work, the iteration's own session is resumed to repair it,
// verification runs again, and only on a second rejection does a cold fix
// agent take over before verification runs a third time. Each verification
// records how many fix runs preceded it, which pins the whole ordering. The
// bead's effort metadata applies to the resumed session — it is the iteration
// agent continuing its own work — but never to the cold fix agent.
func TestLoop_RejectedIterationResumesSessionThenFallsBackToColdAgent(t *testing.T) {
	dir, st := setupTestDir(t)
	ralphDir := filepath.Join(dir, ".ralph")
	promptsDir := filepath.Join(dir, "prompts")
	createPromptTemplates(t, promptsDir)

	backend := &testutil.MutableBackend{
		StubBackend: testutil.StubBackend{
			Remaining:    1,
			Total:        1,
			NextTask:     "fix login",
			NextID:       "ralph-resume",
			BackendLabel: "beads",
		},
		Metadata: map[string]map[string]string{"ralph-resume": {"effort": "high"}},
	}
	gm := git.NewStub(git.StubRepoConfig{
		ProjectDir:     dir,
		WorkDir:        dir,
		HeadRev:        "before",
		DiffFullResult: "diff --git a/x b/x",
	})

	var fixRuns []claude.RunConfig
	var fixRunsBeforeVerify []int
	iterationRuns := 0
	iterationRunsAtFirstVerify := 0

	logger := logging.NewWithWriter(io.Discard)
	cfg := Config{
		Dirs:          workctx.WorkContext{ProjectDir: dir, WorkDir: dir, RalphDir: ralphDir, PromptsDir: promptsDir},
		MaxIterations: 1,
		CallsPerHour:  80,
		WorkingModel:  fixLoopTestWorkingModel,
		FixModel:      fixLoopTestFixModel,
	}
	l := New(cfg, Modules{
		State:       st,
		Git:         gm,
		TaskBackend: backend,
		Logger:      logger,
		Verifier: newTestVerifier(t, cfg, logger, verifierTestStubs{
			querier: &stubQuerier{fn: func(context.Context, string, string, string) (string, error) {
				if len(fixRunsBeforeVerify) == 0 {
					iterationRunsAtFirstVerify = iterationRuns
				}
				fixRunsBeforeVerify = append(fixRunsBeforeVerify, len(fixRuns))
				if len(fixRunsBeforeVerify) <= 2 {
					return rejectVerdict("missing error handling"), nil
				}
				return approveVerdict("looks good"), nil
			}},
			newRunner: newStubFixRunners(sequencedRunnerConfig{Runs: &fixRuns}),
		}),
		Connectivity: onlineStubConnectivity(),
	})
	l.runner = &signalCallingRunner{
		onRun: func() {
			iterationRuns++
			backend.Lock()
			backend.Completed = 1
			backend.Remaining = 0
			backend.Unlock()
			gm.CommitAll("simulated agent commit")
		},
		result: claude.Result{Summary: "done", SessionID: fixLoopTestSession},
	}

	_ = l.Run(context.Background())

	if iterationRunsAtFirstVerify != 1 {
		t.Fatalf("expected the iteration agent to have run once before the first verification, got %d", iterationRunsAtFirstVerify)
	}
	if want := []int{0, 1, 2}; !slices.Equal(fixRunsBeforeVerify, want) {
		t.Fatalf("fix runs completed before each verification = %v, want %v (verify, resume, verify, cold fix, verify)", fixRunsBeforeVerify, want)
	}
	if len(fixRuns) != 2 {
		t.Fatalf("expected a resumed session then a cold fix agent, got %d fix runs", len(fixRuns))
	}
	if fixRuns[0].ResumeSessionID != fixLoopTestSession || fixRuns[0].Model != fixLoopTestWorkingModel {
		t.Errorf("first fix run must resume %q on %q, got resume %q model %q", fixLoopTestSession, fixLoopTestWorkingModel, fixRuns[0].ResumeSessionID, fixRuns[0].Model)
	}
	if !strings.Contains(fixRuns[0].Prompt, "missing error handling") {
		t.Errorf("resumed session must be told why verification failed, got prompt %q", fixRuns[0].Prompt)
	}
	if fixRuns[1].ResumeSessionID != "" || fixRuns[1].Model != fixLoopTestFixModel {
		t.Errorf("second fix run must be a cold fix agent on %q, got resume %q model %q", fixLoopTestFixModel, fixRuns[1].ResumeSessionID, fixRuns[1].Model)
	}
	if fixRuns[0].Effort != "high" {
		t.Errorf("resumed session must keep the bead's effort %q, got %q", "high", fixRuns[0].Effort)
	}
	if fixRuns[1].Effort != "" {
		t.Errorf("cold fix agent must run without effort, got %q", fixRuns[1].Effort)
	}
}
