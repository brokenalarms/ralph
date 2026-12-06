package agent

import (
	"slices"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
)

// Proves non-interactive agents (iteration/fix runs and verifier queries)
// start with every hook disabled, so a project's SessionStart hook (such as
// bd's `bd prime --hook-json`) never injects instructions into them, while
// project CLAUDE.md / AGENTS.md still load via --setting-sources project.
func TestSpawn_NonInteractiveDisablesHooksButLoadsProjectSettings(t *testing.T) {
	cases := map[string]func(*testing.T, *Runner){
		"run":   spawnRun,
		"query": spawnQuery,
	}
	for name, spawn := range cases {
		t.Run(name, func(t *testing.T) {
			args := fakeClaude(t)
			spawn(t, New(Config{Logger: &testLogger{}}))

			got := args()
			if v, _ := flagValue(got, "--settings"); v != claude.DisableAllHooksSettings {
				t.Errorf("--settings = %q, want %q", v, claude.DisableAllHooksSettings)
			}
			if v, _ := flagValue(got, "--setting-sources"); v != "project" {
				t.Errorf("--setting-sources = %q, want project", v)
			}
		})
	}
}

// Proves interactive sessions (task manager, review) keep the user's and
// project's settings and hooks, so bd's session hook still reaches them.
func TestInteractive_KeepsHooksAndAllSettingSources(t *testing.T) {
	args := fakeClaude(t)
	spawnInteractive(t, New(Config{Logger: &testLogger{}}))

	got := args()
	for _, flag := range []string{"--settings", "--setting-sources"} {
		if slices.Contains(got, flag) {
			t.Errorf("interactive session passed %s: %v", flag, got)
		}
	}
}
