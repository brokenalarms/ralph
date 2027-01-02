package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/state"
)

const exitTestBranch = "ralph/task/20260701-01"
const exitTestWorkDir = "/tmp/ralph/.ralph/worktrees/ralph-task-20260701-01"
const exitTestSessionID = "12345678-1234-4567-89ab-123456789abc"

// Proves: a `ralph task` session that ends without leaving anything behind —
// no uncommitted edits, no commits ahead of origin/main — has its worktree
// removed automatically, with no question asked. Every such session used to
// leak its worktree because the old prompt defaulted to Keep on an empty or
// EOF stdin, which is what a closed pane, a Ctrl-C or a killed tmux produces.
func TestCleanupTaskWorktree_RemovesWorktreeWithNothingToLose(t *testing.T) {
	gm := git.NewStub(git.StubRepoConfig{WorktreeBranch: exitTestBranch})
	var out strings.Builder

	cleanupTaskWorktree(&out, gm, exitTestWorkDir, exitTestBranch, exitTestSessionID)

	inspector := gm.(git.StubInspector)
	if got := inspector.GetRemoveWorktreeForBranchCalls(); got != 1 {
		t.Errorf("RemoveWorktreeForBranch calls = %d, want 1", got)
	}
	if got := inspector.GetRemovedWorktreeForBranch(); got != exitTestBranch {
		t.Errorf("removed branch = %q, want %q", got, exitTestBranch)
	}
}

// Proves: a worktree holding uncommitted edits survives the session and the
// user is told where it is, so hands-on work in progress is never destroyed
// by the automatic cleanup.
func TestCleanupTaskWorktree_KeepsDirtyWorktreeAndPrintsPath(t *testing.T) {
	gm := git.NewStub(git.StubRepoConfig{WorktreeBranch: exitTestBranch, HasUncommitted: true})
	var out strings.Builder

	cleanupTaskWorktree(&out, gm, exitTestWorkDir, exitTestBranch, exitTestSessionID)

	if got := gm.(git.StubInspector).GetRemoveWorktreeForBranchCalls(); got != 0 {
		t.Errorf("RemoveWorktreeForBranch calls = %d, want 0 for a dirty worktree", got)
	}
	if !strings.Contains(out.String(), exitTestWorkDir) {
		t.Errorf("kept-worktree notice should name the worktree path %q, got:\n%s", exitTestWorkDir, out.String())
	}
	if !strings.Contains(out.String(), exitTestBranch) {
		t.Errorf("kept-worktree notice should name the branch %q, got:\n%s", exitTestBranch, out.String())
	}
}

// Proves: a worktree whose branch carries commits that are not on
// origin/main survives, so unpushed local commits are never discarded even
// when the working tree itself is clean.
func TestCleanupTaskWorktree_KeepsWorktreeWithCommitsAhead(t *testing.T) {
	gm := git.NewStub(git.StubRepoConfig{
		WorktreeBranch:   exitTestBranch,
		LogOnelineResult: "abc1234 hands-on fix",
	})
	var out strings.Builder

	cleanupTaskWorktree(&out, gm, exitTestWorkDir, exitTestBranch, exitTestSessionID)

	if got := gm.(git.StubInspector).GetRemoveWorktreeForBranchCalls(); got != 0 {
		t.Errorf("RemoveWorktreeForBranch calls = %d, want 0 with commits ahead of origin/main", got)
	}
	if !strings.Contains(out.String(), exitTestWorkDir) {
		t.Errorf("kept-worktree notice should name the worktree path %q, got:\n%s", exitTestWorkDir, out.String())
	}
}

// Proves: the resume command is printed on every exit, whether the worktree
// was removed or kept — resuming no longer depends on the old worktree
// surviving, so the hint is always actionable.
func TestCleanupTaskWorktree_PrintsResumeHintInBothOutcomes(t *testing.T) {
	cases := []struct {
		name string
		cfg  git.StubRepoConfig
	}{
		{name: "removed", cfg: git.StubRepoConfig{WorktreeBranch: exitTestBranch}},
		{name: "kept", cfg: git.StubRepoConfig{WorktreeBranch: exitTestBranch, HasUncommitted: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder

			cleanupTaskWorktree(&out, git.NewStub(tc.cfg), exitTestWorkDir, exitTestBranch, exitTestSessionID)

			if !strings.Contains(out.String(), "ralph task --resume "+exitTestSessionID) {
				t.Errorf("exit output should carry the resume command, got:\n%s", out.String())
			}
		})
	}
}

// Proves: ending a `ralph review` session disposes of its worktree the way a
// task session does — removed through RemoveWorktreeForBranch when nothing is
// left to lose — and never through RemoveWorktree, which wipes the loop's
// resume markers in state.json. A loop running on the same project must keep
// its worktree_dir and worktree_branch across a review session ending.
func TestFinishReviewSession_KeepsLoopStateAndRemovesOnlyItsOwnWorktree(t *testing.T) {
	ralphDir := filepath.Join(t.TempDir(), ".ralph")
	os.MkdirAll(ralphDir, 0o755)
	st := state.NewStore(ralphDir)
	st.Init()
	st.Write("worktree_dir", "/loop/worktree")
	st.Write("worktree_branch", "ralph/next")

	gm := git.NewStub(git.StubRepoConfig{WorktreeBranch: exitTestBranch})
	var out strings.Builder
	finishReviewSession(&out, gm, ralphDir, exitTestWorkDir, logging.NewWithWriter(io.Discard))

	inspector := gm.(git.StubInspector)
	if got := inspector.GetRemoveWorktreeCalls(); got != 0 {
		t.Errorf("RemoveWorktree calls = %d, want 0", got)
	}
	if got := inspector.GetRemovedWorktreeForBranch(); got != exitTestBranch {
		t.Errorf("removed branch = %q, want the review session's %q", got, exitTestBranch)
	}
	loaded, _ := st.Load()
	if loaded.WorktreeDir != "/loop/worktree" || loaded.WorktreeBranch != "ralph/next" {
		t.Errorf("loop worktree markers changed: dir=%q branch=%q", loaded.WorktreeDir, loaded.WorktreeBranch)
	}
}

// Proves: a review worktree with uncommitted edits survives the session, as a
// task worktree does, so hands-on work in a review is never deleted.
func TestFinishReviewSession_KeepsDirtyWorktree(t *testing.T) {
	ralphDir := filepath.Join(t.TempDir(), ".ralph")
	os.MkdirAll(ralphDir, 0o755)
	gm := git.NewStub(git.StubRepoConfig{WorktreeBranch: exitTestBranch, HasUncommitted: true})
	var out strings.Builder
	finishReviewSession(&out, gm, ralphDir, exitTestWorkDir, logging.NewWithWriter(io.Discard))

	if got := gm.(git.StubInspector).GetRemoveWorktreeForBranchCalls(); got != 0 {
		t.Errorf("RemoveWorktreeForBranch calls = %d, want 0 for a dirty worktree", got)
	}
	if !strings.Contains(out.String(), exitTestWorkDir) {
		t.Errorf("kept-worktree notice should name %q, got:\n%s", exitTestWorkDir, out.String())
	}
}
