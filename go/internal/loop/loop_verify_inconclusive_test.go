package loop

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/verifier"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// A verifier query that fails or returns an undecodable verdict is an
// infrastructure fault, not a verdict: the pipeline must abort without
// approving the work, without spawning a fix agent, without consuming an
// LLM-verify attempt, and without skipping the task — so the bead is simply
// retried on a later iteration.
func TestRunVerifyPipeline_InconclusiveVerdict_AbortsWithoutFixOrSkip(t *testing.T) {
	cases := map[string]func() (string, error){
		"query error":         func() (string, error) { return "", errors.New("rate limited") },
		"undecodable verdict": func() (string, error) { return `{"verdict":"maybe","reason":"unsure"}`, nil },
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			dir, st := setupTestDir(t)
			ralphDir := filepath.Join(dir, ".ralph")
			promptsDir := filepath.Join(dir, "prompts")
			os.MkdirAll(promptsDir, 0o755)
			os.WriteFile(filepath.Join(promptsDir, "verify-review.md"), []byte("test {{TASK_TITLE}} {{DIFF}}"), 0o644)

			gm := git.NewStub(git.StubRepoConfig{ProjectDir: dir, WorkDir: dir, DiffFullResult: "+ stub diff"})
			backend := &testutil.StubBackend{Remaining: 1, Total: 1, Description: "test task"}
			cfg := Config{
				Dirs:          workctx.WorkContext{ProjectDir: dir, WorkDir: dir, RalphDir: ralphDir, PromptsDir: promptsDir},
				MaxIterations: 5,
				CallsPerHour:  80,
			}
			fixAgentSpawned := false
			llmCalls := 0
			logger := logging.NewWithWriter(io.Discard)
			l := New(cfg, Modules{
				State:       st,
				Git:         gm,
				TaskBackend: backend,
				Logger:      logger,
				Verifier: newTestVerifier(t, cfg, logger, verifierTestStubs{
					newRunner: func() verifier.Runner {
						fixAgentSpawned = true
						return &stubRunner{result: stubResult(true, "fixed")}
					},
					querier: &stubQuerier{fn: func(_ context.Context, _, _, _ string) (string, error) {
						llmCalls++
						return reply()
					}},
				}),
			})

			verified, skipReason := l.runVerifyPipeline(verifyPipelineInput{
				ctx: context.Background(), headBefore: "abc123",
				workDir: dir, rawLogPath: filepath.Join(ralphDir, "raw.log"),
				taskID: "test-inconclusive", nextTask: "Inconclusive test",
			})

			if verified {
				t.Fatal("inconclusive verdict must not verify the work")
			}
			if skipReason != "" {
				t.Errorf("inconclusive verdict must not skip the task, got skip reason %q", skipReason)
			}
			if fixAgentSpawned {
				t.Error("inconclusive verdict must not spawn a fix agent")
			}
			if llmCalls != 1 {
				t.Errorf("expected a single LLM verify call before aborting, got %d", llmCalls)
			}
			if backend.SkippedTask != "" {
				t.Errorf("expected no task skipped, got %q", backend.SkippedTask)
			}
		})
	}
}
