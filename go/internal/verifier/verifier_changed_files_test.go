package verifier

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/brokenalarms/ralph/internal/logging"
)

// The baseline checks the whole base before the agent changes anything, so it
// must not narrow itself with CHANGED_FILES; the runs after the agent pass the
// branch's changed files so the project can skip checks nothing touched.
func TestVerifier_ChangedFilesReachPostAgentRunButNotBaseline(t *testing.T) {
	dir := t.TempDir()
	makefile := "ralph-verify:\n\t@printf '%s' \"$${CHANGED_FILES-UNSET}\" > seen.txt\n"
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte(makefile), 0o644)
	v := New(Config{}, logging.NewWithWriter(io.Discard), nil, nil)
	seen := func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "seen.txt"))
		return string(b)
	}

	v.RunBaselineTests(BaselineInput{Ctx: context.Background(), WorkDir: dir})
	if got := seen(); got != "UNSET" {
		t.Errorf("baseline saw CHANGED_FILES=%q, want it unset", got)
	}

	v.RunTests(context.Background(), dir, []string{"web/a.ts"})
	if got := seen(); got != "web/a.ts" {
		t.Errorf("post-agent run saw CHANGED_FILES=%q, want web/a.ts", got)
	}
}
