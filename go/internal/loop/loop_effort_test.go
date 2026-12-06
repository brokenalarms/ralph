package loop

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/config"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/workctx"
)

func runAgentWithMetadata(t *testing.T, metadata map[string]string) (claude.RunConfig, string) {
	t.Helper()
	dir, st := setupTestDir(t)
	ralphDir := filepath.Join(dir, ".ralph")
	promptsDir := filepath.Join(dir, "prompts")
	createPromptTemplates(t, promptsDir)

	cfg := Config{
		Dirs:          workctx.WorkContext{ProjectDir: dir, WorkDir: dir, RalphDir: ralphDir, PromptsDir: promptsDir},
		MaxIterations: 1,
		CallsPerHour:  80,
		WorkingModel:  "opus",
	}
	var buf bytes.Buffer
	logger := logging.NewWithWriter(&buf)
	l := New(cfg, Modules{
		State:       st,
		Git:         git.NewStub(git.StubRepoConfig{ProjectDir: dir, WorkDir: dir}),
		TaskBackend: &testutil.MutableBackend{Metadata: map[string]map[string]string{"ralph-abc": metadata}},
		Logger:      logger,
		Verifier:    newTestVerifier(t, cfg, logger),
	})

	var captured claude.RunConfig
	l.runner = &stubRunner{onRunCfg: func(cfg claude.RunConfig) {
		captured = cfg
	}}

	l.runAgent(context.Background(), taskContext{id: "ralph-abc", title: "Fix something"}, 0)

	return captured, buf.String()
}

// Proves a bead's effort metadata, at every level Claude Code accepts, reaches
// the iteration agent's run and is announced with its provenance.
func TestRunAgent_EffortMetadata_ReachesRunner(t *testing.T) {
	for _, level := range config.EffortLevels {
		t.Run(level, func(t *testing.T) {
			got, log := runAgentWithMetadata(t, map[string]string{"effort": level})

			if got.Effort != level {
				t.Errorf("Effort = %q, want %q", got.Effort, level)
			}
			want := "Agent effort: " + level + " (set by bead effort metadata)"
			if !strings.Contains(log, want) {
				t.Errorf("log missing %q: %s", want, log)
			}
		})
	}
}

// Proves a bead without effort metadata runs on the CLI default, silently.
func TestRunAgent_NoEffortMetadata_LeavesEffortUnset(t *testing.T) {
	got, log := runAgentWithMetadata(t, nil)

	if got.Effort != "" {
		t.Errorf("Effort = %q, want unset", got.Effort)
	}
	if strings.Contains(log, "Agent effort") {
		t.Errorf("unexpected effort log line: %s", log)
	}
}

// Proves a mistyped effort level is reported to the user and never handed to
// the CLI.
func TestRunAgent_UnrecognizedEffortMetadata_WarnsAndLeavesEffortUnset(t *testing.T) {
	got, log := runAgentWithMetadata(t, map[string]string{"effort": "turbo"})

	if got.Effort != "" {
		t.Errorf("Effort = %q, want unset", got.Effort)
	}
	if !strings.Contains(log, "unrecognized effort metadata") || !strings.Contains(log, "turbo") {
		t.Errorf("expected warning naming the unrecognized value, got: %s", log)
	}
	if strings.Contains(log, "Agent effort") {
		t.Errorf("unexpected effort log line: %s", log)
	}
}
