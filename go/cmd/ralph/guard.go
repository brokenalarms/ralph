package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// guardEditToolMatcher is the PreToolUse matcher for the file-mutation tools
// the main-checkout guard covers.
const guardEditToolMatcher = "Edit|Write|NotebookEdit"

const guardEditScript = "guard-edit.sh"

// writeTaskGuardSettings installs the main-checkout guard into the task
// session's worktree by writing a Claude Code settings file that registers a
// PreToolUse hook for Edit/Write/NotebookEdit. The hook runs
// `sh <scriptsDir>/guard-edit.sh <projectDir>`, which blocks edits into the
// main checkout; it goes through sh so the extracted script needs no exec bit. The file is written under the worktree's own .claude/
// directory (settings.local.json, additive to any tracked settings.json) so it
// loads at session start and is removed when the worktree is cleaned up.
// Nothing is written to the project root or user-level Claude settings.
func writeTaskGuardSettings(workDir, projectDir, scriptsDir string) error {
	hookCmd := fmt.Sprintf("sh %s %s", shellQuote(filepath.Join(scriptsDir, guardEditScript)), shellQuote(projectDir))
	settings := map[string]any{
		"hooks": map[string]any{
			"PreToolUse": []any{
				map[string]any{
					"matcher": guardEditToolMatcher,
					"hooks": []any{
						map[string]any{
							"type":    "command",
							"command": hookCmd,
						},
					},
				},
			},
		},
	}

	claudeDir := filepath.Join(workDir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", claudeDir, err)
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	dest := filepath.Join(claudeDir, "settings.local.json")
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", dest, err)
	}
	return nil
}

// shellQuote wraps s in single quotes for safe embedding in the hook command
// string, which Claude Code executes via the shell. Any embedded single quote
// is escaped using the '\” idiom.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// requireJQ reports an error when jq is not on PATH: guard-edit.sh parses the
// hook payload with it, so a task session without jq would run unguarded.
func requireJQ() error {
	if _, err := exec.LookPath("jq"); err != nil {
		return fmt.Errorf("ralph task requires jq on PATH for its main-checkout edit guard: %w", err)
	}
	return nil
}
