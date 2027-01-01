package loop

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/simulator"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// runOneTaskWithSimulator runs the loop over a single task with the given
// simulator and reports whether the agent ran, and whether the project's app
// was still installed at the moment it started.
func runOneTaskWithSimulator(t *testing.T, sim *simulator.Stub) (agentRan, installedAtAgentStart bool) {
	t.Helper()
	dir, st := setupTestDir(t)
	ralphDir := filepath.Join(dir, ".ralph")
	promptsDir := filepath.Join(dir, "prompts")
	createPromptTemplates(t, promptsDir)

	backend := &testutil.MutableBackend{
		StubBackend: testutil.StubBackend{
			Remaining:    1,
			Total:        1,
			NextTask:     "task A",
			NextID:       "ralph-aaa",
			BackendLabel: "beads",
		},
	}
	runner := &stubRunner{
		onRun: func() {
			agentRan = true
			installedAtAgentStart = sim.AppInstalled()
			backend.Lock()
			backend.Remaining = 0
			backend.Completed = 1
			backend.Unlock()
		},
		result: claude.Result{Completed: true},
	}

	cfg := Config{
		Dirs: workctx.WorkContext{
			ProjectDir: dir,
			WorkDir:    dir,
			RalphDir:   ralphDir,
			PromptsDir: promptsDir,
		},
		MaxIterations: 3,
		CallsPerHour:  80,
	}
	logger := logging.NewWithWriter(io.Discard)
	l := New(cfg, Modules{
		State:        st,
		Git:          git.NewStub(git.StubRepoConfig{ProjectDir: dir, WorkDir: dir}),
		TaskBackend:  backend,
		Logger:       logger,
		Verifier:     newTestVerifier(t, cfg, logger),
		Connectivity: onlineStubConnectivity(),
		Runner:       runner,
		Simulator:    sim,
	})

	if err := l.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return agentRan, installedAtAgentStart
}

// One simulator serves every task in a loop run. This locks in the ordering
// that makes that safe: the app a previous task left installed is removed
// before the next task's agent starts, not after it or alongside it. The app
// starts installed, so the assertion fails if the reset is skipped or moved
// behind the agent run.
func TestLoop_SimulatorAppIsResetBeforeAgentRuns(t *testing.T) {
	sim := simulator.NewStub(simulator.StubConfig{AppInstalled: true})

	agentRan, installedAtAgentStart := runOneTaskWithSimulator(t, sim)

	if !agentRan {
		t.Fatal("the agent never ran, so the ordering was not exercised")
	}
	if installedAtAgentStart {
		t.Error("the previous task's app was still installed when the agent started")
	}
}

// A simulator that refuses the uninstall must not cost the task: the agent
// still runs, and reinstalls over whatever is there.
func TestLoop_SimulatorResetFailureStillRunsAgent(t *testing.T) {
	sim := simulator.NewStub(simulator.StubConfig{
		AppInstalled: true,
		ResetErr:     errors.New("simctl: connection interrupted"),
	})

	agentRan, installedAtAgentStart := runOneTaskWithSimulator(t, sim)

	if !agentRan {
		t.Fatal("the agent did not run after a failed simulator reset")
	}
	if !installedAtAgentStart {
		t.Error("precondition: the failed reset should have left the app installed")
	}
}
