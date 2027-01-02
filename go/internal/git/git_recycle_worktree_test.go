package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupRecycleRepo(t *testing.T, keep []string) (*repo, string) {
	t.Helper()
	project, _ := initBareRepo(t)
	writeFile(t, project, "tracked.txt", "on main\n")
	run(t, "git", "-C", project, "commit", "-m", "add tracked")
	run(t, "git", "-C", project, "push", "origin", "main")

	mgr := newRepoForTest(Config{
		ProjectDir:    project,
		RalphDir:      filepath.Join(project, ".ralph"),
		BaseBranch:    "main",
		Logger:        &testLog{},
		KeepBuildDirs: keep,
	}, nil, withRunner(&execRunner{}), withState(newMemState()))
	if err := mgr.SetupWorktree(context.Background()); err != nil {
		t.Fatalf("SetupWorktree: %v", err)
	}
	run(t, "git", "-C", mgr.workDir, "config", "user.name", "test")
	run(t, "git", "-C", mgr.workDir, "config", "user.email", "test@test")
	return mgr, project
}

func mkfile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Between tasks in one run, the worktree is reset to exactly the new base
// while the configured build folders survive, so the next task's first build
// is incremental instead of from nothing. Everything the finished task left —
// commits, tracked edits, untracked files, other ignored output — must go, or
// the next task would start from a tree that is not the base.
func TestRecycleWorktree_KeepsBuildDirsAndResetsEverythingElse(t *testing.T) {
	mgr, project := setupRecycleRepo(t, []string{".build", "build/"})
	wt := mgr.workDir

	if err := mgr.RenameBranchForTask("finished task", "ralph-done"); err != nil {
		t.Fatalf("RenameBranchForTask: %v", err)
	}
	finishedBranch := mgr.worktreeBranch
	writeFile(t, wt, "committed.txt", "task work\n")
	run(t, "git", "-C", wt, "commit", "-m", "task work")
	if err := os.WriteFile(filepath.Join(wt, "tracked.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(wt, "untracked.txt"))
	mkfile(t, filepath.Join(wt, ".build", "debug", "module.o"))
	mkfile(t, filepath.Join(wt, "build", "Index", "store"))
	mkfile(t, filepath.Join(wt, "node_modules", "pkg", "index.js"))
	mkfile(t, filepath.Join(wt, "src", "build", "nested.o"))

	if !mgr.RecycleWorktree(context.Background()) {
		t.Fatal("RecycleWorktree reported the worktree was not reused")
	}

	if mgr.workDir != wt {
		t.Errorf("workDir moved from %q to %q; the same directory must be reused", wt, mgr.workDir)
	}
	for _, kept := range []string{".build/debug/module.o", "build/Index/store"} {
		if !exists(filepath.Join(wt, kept)) {
			t.Errorf("kept build output %s was removed", kept)
		}
	}
	for _, gone := range []string{"committed.txt", "untracked.txt", "node_modules", "src/build"} {
		if exists(filepath.Join(wt, gone)) {
			t.Errorf("%s survived the reset; only the configured root folders may", gone)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(wt, "tracked.txt")); string(b) != "on main\n" {
		t.Errorf("tracked.txt = %q, want the base's content", b)
	}
	head := cmdOutput(t, "git", "-C", wt, "rev-parse", "HEAD")
	base := cmdOutput(t, "git", "-C", project, "rev-parse", "origin/main")
	if strings.TrimSpace(head) != strings.TrimSpace(base) {
		t.Errorf("HEAD %s is not origin/main %s", head, base)
	}
	if mgr.worktreeBranch != WipBranchName() {
		t.Errorf("branch = %q, want the wip placeholder %q", mgr.worktreeBranch, WipBranchName())
	}
	if got, _ := mgr.state.Read("worktree_branch"); got != WipBranchName() {
		t.Errorf("state worktree_branch = %q, want %q", got, WipBranchName())
	}
	if refExistsForTest(t, project, "refs/heads/"+finishedBranch) {
		t.Errorf("finished task's branch %s should be deleted", finishedBranch)
	}
}

// With no folders configured the loop keeps its existing lifecycle — remove the
// worktree and make a new one — so RecycleWorktree must leave it alone.
func TestRecycleWorktree_NoKeptDirsLeavesWorktreeForRemoval(t *testing.T) {
	mgr, _ := setupRecycleRepo(t, nil)
	mkfile(t, filepath.Join(mgr.workDir, "untracked.txt"))

	if mgr.RecycleWorktree(context.Background()) {
		t.Fatal("RecycleWorktree reused the worktree with no keep_build_dirs configured")
	}
	if !exists(filepath.Join(mgr.workDir, "untracked.txt")) {
		t.Error("RecycleWorktree changed the worktree even though it did not reuse it")
	}
}
