package git

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

func setupChangedFilesRepo(t *testing.T) *repo {
	t.Helper()
	project, _ := initBareRepo(t)
	mgr := newRepoForTest(Config{ProjectDir: project, RalphDir: filepath.Join(project, ".ralph"), BaseBranch: "main", Logger: &testLog{}},
		nil, withRunner(&execRunner{}), withState(newMemState()))
	if err := mgr.SetupWorktree(context.Background()); err != nil {
		t.Fatalf("SetupWorktree: %v", err)
	}
	run(t, "git", "-C", mgr.workDir, "config", "user.name", "test")
	run(t, "git", "-C", mgr.workDir, "config", "user.email", "test@test")
	return mgr
}

// CHANGED_FILES tells a project's verify command what a task changed. For a
// stacked task that is what it adds on top of its parent branch, not the
// parent's own changes, or every stacked task would re-check the whole stack.
func TestChangedFilesFromBase_UsesStackParentWhenStacked(t *testing.T) {
	mgr := setupChangedFilesRepo(t)
	wt := mgr.workDir

	writeFile(t, wt, "parent.txt", "parent\n")
	run(t, "git", "-C", wt, "commit", "-m", "parent task")
	run(t, "git", "-C", wt, "push", "origin", "HEAD:refs/heads/ralph/parent")
	run(t, "git", "-C", wt, "fetch", "origin")
	mgr.SetPrevBranch("ralph/parent")

	writeFile(t, wt, "child.txt", "child\n")
	run(t, "git", "-C", wt, "commit", "-m", "child task")
	writeFile(t, wt, "staged.txt", "staged\n")

	got := mgr.ChangedFilesFromBase()
	want := []string{"staged.txt", "child.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ChangedFilesFromBase() = %q, want %q", got, want)
	}
}

// A branch with no changes still gets a list, empty, so the verify command
// sees CHANGED_FILES set and runs nothing rather than everything.
func TestChangedFilesFromBase_EmptyNotNilWithNoChanges(t *testing.T) {
	mgr := setupChangedFilesRepo(t)
	if got := mgr.ChangedFilesFromBase(); got == nil || len(got) != 0 {
		t.Errorf("ChangedFilesFromBase() = %#v, want an empty non-nil list", got)
	}
}
