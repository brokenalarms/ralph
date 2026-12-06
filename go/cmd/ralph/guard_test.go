package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brokenalarms/ralph/internal/config"
	"github.com/brokenalarms/ralph/internal/logging"
)

// Proves: guard-edit.sh blocks main-checkout edits and allows worktree,
// Claude worktree, outside-project, sibling-prefix, relative-in-worktree and
// malformed-payload cases — running its shell test inside the Go suite so the
// project test command covers it.
func TestGuardEditScript(t *testing.T) {
	out, err := exec.Command("bash", filepath.Join("prompts", "scripts", "guard-edit_test.sh")).CombinedOutput()
	if err != nil {
		t.Fatalf("guard-edit_test.sh failed: %v\n%s", err, out)
	}
}

// Proves: writeTaskGuardSettings writes a settings file inside the session
// worktree's .claude dir registering a PreToolUse hook for Edit, Write and
// NotebookEdit whose command runs guard-edit.sh from the scripts dir via sh —
// not the ralph binary — and that the command, executed as Claude Code would,
// blocks an edit into the main checkout. Nothing is written to the project root.
func TestWriteTaskGuardSettings(t *testing.T) {
	project := t.TempDir()
	workDir := filepath.Join(project, ".ralph", "worktrees", "ralph-task-20260710-01")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workdir: %v", err)
	}
	scriptsDir, err := filepath.Abs(filepath.Join("prompts", "scripts"))
	if err != nil {
		t.Fatal(err)
	}

	if err := writeTaskGuardSettings(workDir, project, scriptsDir); err != nil {
		t.Fatalf("writeTaskGuardSettings: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(workDir, ".claude", "settings.local.json"))
	if err != nil {
		t.Fatalf("reading settings file: %v", err)
	}

	var settings struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("settings file is not valid JSON: %v", err)
	}

	if len(settings.Hooks.PreToolUse) != 1 || len(settings.Hooks.PreToolUse[0].Hooks) != 1 {
		t.Fatalf("expected exactly one PreToolUse hook entry, got %+v", settings.Hooks.PreToolUse)
	}
	entry := settings.Hooks.PreToolUse[0]
	for _, tool := range []string{"Edit", "Write", "NotebookEdit"} {
		if !strings.Contains(entry.Matcher, tool) {
			t.Errorf("matcher %q does not cover %s", entry.Matcher, tool)
		}
	}
	cmd := entry.Hooks[0].Command
	want := fmt.Sprintf("sh %s %s", shellQuote(filepath.Join(scriptsDir, "guard-edit.sh")), shellQuote(project))
	if cmd != want {
		t.Errorf("hook command = %q, want %q", cmd, want)
	}

	hook := exec.Command("sh", "-c", cmd)
	hook.Stdin = strings.NewReader(fmt.Sprintf(`{"tool_input":{"file_path":%q}}`, filepath.Join(project, "main.go")))
	var stderr bytes.Buffer
	hook.Stderr = &stderr
	err = hook.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Errorf("hook on a main-checkout edit: err = %v, want exit 2", err)
	}
	if !strings.Contains(stderr.String(), "refusing to edit") {
		t.Errorf("hook stderr = %q, want the refusal message", stderr.String())
	}

	if _, err := os.Stat(filepath.Join(project, "settings.local.json")); !os.IsNotExist(err) {
		t.Errorf("guard settings must not be written to the project root")
	}
	if _, err := os.Stat(filepath.Join(project, ".claude", "settings.local.json")); !os.IsNotExist(err) {
		t.Errorf("guard settings must not be written to the project-root .claude dir")
	}
}

// Proves: `ralph task` refuses to start, with an error naming jq, when jq is
// not on PATH — the edit guard hook cannot run without it.
func TestHandleTask_RequiresJQ(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer

	code := handleTask(config.Subcommand{Name: "task", Dir: t.TempDir()}, logging.NewWithWriter(&out))

	if code == 0 {
		t.Fatal("handleTask exit code = 0 without jq on PATH, want non-zero")
	}
	if !strings.Contains(out.String(), "jq") {
		t.Errorf("error output %q does not name jq", out.String())
	}
}

// Proves: `ralph guard-edit` is no longer a subcommand — ralph never
// registers hidden subcommands for its hooks to call back into.
func TestGuardEditIsUnknownSubcommand(t *testing.T) {
	if sub, ok := config.ParseSubcommand([]string{"guard-edit"}); ok {
		t.Fatalf("guard-edit parsed as subcommand %+v, want unknown", sub)
	}
}
