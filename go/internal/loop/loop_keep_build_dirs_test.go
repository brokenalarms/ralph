package loop

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/state"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// With keep_build_dirs set, a project's build output carries from one task to
// the next within a run, so the next task's first build is incremental rather
// than from nothing. The second task must still start from exactly the base —
// the first task's untracked files and unlisted ignored output gone — and when
// the loop exits no worktree is left on disk, so the next run builds from
// nothing and the build cache never outlives the loop.
func TestIntegrationReal_KeepBuildDirs_BuildOutputSurvivesToNextTaskOnly(t *testing.T) {
	setup := newGitIntegrationSetup(t)
	os.WriteFile(filepath.Join(setup.projectDir, ".gitignore"), []byte("build/\nnode_modules/\n"), 0o644)
	gitCmd(t, setup.projectDir, "git", "add", ".gitignore")
	gitCmd(t, setup.projectDir, "git", "commit", "-m", "ignore build output")
	gitCmd(t, setup.projectDir, "git", "push", "origin", "main")
	promptsDir := filepath.Join(setup.projectDir, "prompts")
	createPromptTemplatesIn(t, promptsDir)

	backend := &testutil.TrackingBackend{
		MutableBackend: testutil.MutableBackend{
			StubBackend: testutil.StubBackend{
				Remaining: 2, Total: 2,
				NextTask: "task one", NextID: "ralph-kb1",
				BackendLabel: "beads",
			},
		},
	}
	ghCfg := git.StubGitHubConfig{
		Available: true,
		PRs: []git.StubPR{
			{Number: 21, Base: "main", State: git.PRStateOpen},
			{Number: 22, Base: "main", State: git.PRStateOpen},
		},
	}
	logger := logging.NewWithWriter(io.Discard)
	gm, initialWorkDir := withWorktreeKeeping(t, setup, ghCfg, logger, []string{"build"})

	st := state.NewStore(setup.ralphDir)
	st.Init()

	type seen struct {
		workDir                               string
		keptBuild, strayFile, unlistedIgnored bool
	}
	var (
		mu    sync.Mutex
		views []seen
	)

	cfg := Config{
		Dirs: workctx.WorkContext{
			ProjectDir: setup.projectDir,
			WorkDir:    initialWorkDir,
			RalphDir:   setup.ralphDir,
			PromptsDir: promptsDir,
		},
		MaxIterations: 4,
		CallsPerHour:  80,
		AutoMerge:     true,
	}

	runner := &stubRunner{
		onRunCfg: func(rc claude.RunConfig) {
			wd := rc.WorkDir
			mu.Lock()
			views = append(views, seen{
				workDir:         wd,
				keptBuild:       fileExists(filepath.Join(wd, "build", "cache.o")),
				strayFile:       fileExists(filepath.Join(wd, "stray.txt")),
				unlistedIgnored: fileExists(filepath.Join(wd, "node_modules", "pkg.js")),
			})
			first := len(views) == 1
			mu.Unlock()

			gitCmd(t, wd, "git", "config", "user.name", "test")
			gitCmd(t, wd, "git", "config", "user.email", "test@test")
			fname := "task2.txt"
			if first {
				fname = "task1.txt"
				for _, p := range []string{"build/cache.o", "stray.txt", "node_modules/pkg.js"} {
					full := filepath.Join(wd, p)
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			os.WriteFile(filepath.Join(wd, fname), []byte("work\n"), 0o644)
			gitCmd(t, wd, "git", "add", fname)
			gitCmd(t, wd, "git", "commit", "-m", "agent: "+fname)

			backend.Lock()
			if first {
				backend.Completed, backend.Remaining = 1, 1
				backend.NextTask, backend.NextID = "task two", "ralph-kb2"
			} else {
				backend.Completed, backend.Remaining = 2, 0
			}
			backend.Unlock()
		},
		result: claude.Result{Completed: true, Summary: "done"},
	}

	l := New(cfg, Modules{
		State:        st,
		Git:          gm,
		TaskBackend:  backend,
		Logger:       logger,
		Verifier:     newTestVerifier(t, cfg, logger),
		Connectivity: onlineStubConnectivity(),
		VerifyHook:   passingVerifyHook(),
	})
	l.runner = runner

	if err := l.Run(context.Background()); err != nil {
		t.Fatalf("loop.Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(views) < 2 {
		t.Fatalf("expected 2 agent invocations, got %d", len(views))
	}
	if views[0].keptBuild {
		t.Error("a new run's first task must start with no build output")
	}
	second := views[1]
	if second.workDir != views[0].workDir {
		t.Errorf("second task ran in %q, want the reused worktree %q", second.workDir, views[0].workDir)
	}
	if !second.keptBuild {
		t.Error("build/ from the first task did not survive into the second task")
	}
	if second.strayFile {
		t.Error("an untracked file from the first task survived into the second task")
	}
	if second.unlistedIgnored {
		t.Error("ignored output not named in keep_build_dirs survived into the second task")
	}

	entries, _ := os.ReadDir(filepath.Join(setup.ralphDir, "worktrees"))
	for _, e := range entries {
		if e.IsDir() {
			t.Errorf("worktree %s left on disk after the loop exited", e.Name())
		}
	}
	finalState, err := st.Load()
	if err != nil {
		t.Fatalf("st.Load: %v", err)
	}
	if finalState.WorktreeDir != "" {
		t.Errorf("state.WorktreeDir = %q, want empty after the loop exited", finalState.WorktreeDir)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
