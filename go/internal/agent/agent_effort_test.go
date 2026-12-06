package agent

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/brokenalarms/ralph/internal/claude"
)

// Proves a run's requested effort level reaches the claude process.
func TestRun_PassesEffortFlag(t *testing.T) {
	args := fakeClaude(t)
	dir := t.TempDir()
	_, err := New(Config{Logger: &testLogger{}}).Run(claude.RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       filepath.Join(dir, "raw.log"),
		PollInterval: 10 * time.Millisecond,
		Effort:       "high",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if v, _ := flagValue(args(), "--effort"); v != "high" {
		t.Errorf("--effort = %q, want high", v)
	}
}

// Proves runs that request no effort level, and verifier queries, are left on
// the CLI default.
func TestSpawn_OmitsUnrequestedEffortFlag(t *testing.T) {
	cases := map[string]func(*testing.T, *Runner){
		"run":   spawnRun,
		"query": spawnQuery,
	}
	for name, spawn := range cases {
		t.Run(name, func(t *testing.T) {
			args := fakeClaude(t)
			spawn(t, New(Config{Logger: &testLogger{}}))

			if got := args(); slices.Contains(got, "--effort") {
				t.Errorf("--effort passed without being requested: %v", got)
			}
		})
	}
}
