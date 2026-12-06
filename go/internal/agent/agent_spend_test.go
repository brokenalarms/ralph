package agent

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/brokenalarms/ralph/internal/claude"
)

// fakeClaude puts a claude executable on PATH that records the arguments of
// each session invocation, and returns a reader for them.
func fakeClaude(t *testing.T) func() []string {
	t.Helper()
	binDir := t.TempDir()
	argsFile := filepath.Join(binDir, "args")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = --version ] && exit 0\n" +
		"printf '%s\\n' \"$@\" > '" + argsFile + "'\n" +
		"echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"structured_output\":{}}'\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(filepath.ListSeparator)+os.Getenv("PATH"))
	return func() []string {
		data, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatalf("claude was not invoked: %v", err)
		}
		return strings.Split(string(data), "\n")
	}
}

func spawnRun(t *testing.T, r *Runner) {
	t.Helper()
	dir := t.TempDir()
	_, err := r.Run(claude.RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       filepath.Join(dir, "raw.log"),
		PollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func spawnQuery(t *testing.T, r *Runner) {
	t.Helper()
	if _, err := r.Query(context.Background(), claude.QueryConfig{WorkDir: t.TempDir(), Prompt: "test"}); err != nil {
		t.Fatalf("Query: %v", err)
	}
}

func spawnInteractive(t *testing.T, r *Runner) {
	t.Helper()
	r.Stdout, r.Stderr = io.Discard, io.Discard
	if _, err := r.Interactive(t.TempDir(), "system"); err != nil {
		t.Fatalf("Interactive: %v", err)
	}
}

func flagValue(args []string, flag string) (string, bool) {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

// Proves the configured spend cap and fallback models reach every print-mode
// claude process, and that interactive sessions get only the fallback models.
func TestSpawn_PassesConfiguredSpendFlags(t *testing.T) {
	cases := []struct {
		name       string
		spawn      func(*testing.T, *Runner)
		wantBudget bool
	}{
		{"run", spawnRun, true},
		{"query", spawnQuery, true},
		{"interactive", spawnInteractive, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := fakeClaude(t)
			tc.spawn(t, New(Config{Logger: &testLogger{}, MaxBudgetUSD: 2.5, FallbackModel: "sonnet,haiku"}))

			got := args()
			if v, _ := flagValue(got, "--fallback-model"); v != "sonnet,haiku" {
				t.Errorf("--fallback-model = %q, want sonnet,haiku", v)
			}
			v, ok := flagValue(got, "--max-budget-usd")
			if tc.wantBudget && v != "2.5" {
				t.Errorf("--max-budget-usd = %q, want 2.5", v)
			}
			if !tc.wantBudget && ok {
				t.Errorf("--max-budget-usd must not be passed, got %q", v)
			}
		})
	}
}

// Proves that without opting in, no claude invocation carries either flag.
func TestSpawn_OmitsUnsetSpendFlags(t *testing.T) {
	cases := map[string]func(*testing.T, *Runner){
		"run":         spawnRun,
		"query":       spawnQuery,
		"interactive": spawnInteractive,
	}
	for name, spawn := range cases {
		t.Run(name, func(t *testing.T) {
			args := fakeClaude(t)
			spawn(t, New(Config{Logger: &testLogger{}}))

			got := args()
			for _, flag := range []string{"--max-budget-usd", "--fallback-model"} {
				if slices.Contains(got, flag) {
					t.Errorf("%s passed while unset: %v", flag, got)
				}
			}
		})
	}
}
