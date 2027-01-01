package loop

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/simulator"
	"github.com/brokenalarms/ralph/internal/state"
	"github.com/brokenalarms/ralph/internal/tasks"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// simulatorProject is one project directory that loops can be built over.
// Its screenshot directory is known before any loop exists, so a test can
// describe the files an agent will save there.
type simulatorProject struct {
	dir           string
	state         *state.Store
	screenshotDir string
}

func newSimulatorProject(t *testing.T) simulatorProject {
	t.Helper()
	dir, st := setupTestDir(t)
	createPromptTemplates(t, filepath.Join(dir, "prompts"))
	return simulatorProject{dir: dir, state: st, screenshotDir: filepath.Join(dir, ".ralph", "simulator-screenshots")}
}

// simulatorLoopConfig describes a loop over one task of a project, with or
// without an iOS Simulator. Runner is the iteration agent; FixRunners plays
// back the sessions the verifier resumes.
type simulatorLoopConfig struct {
	HasSimulator bool
	Runner       claudeRunner
	FixRunners   sequencedRunnerConfig
	Git          git.StubRepoConfig
	Backend      tasks.Backend
}

type simulatorLoop struct {
	loop *Loop
	git  git.Ops
}

func (p simulatorProject) newLoop(t *testing.T, cfg simulatorLoopConfig) simulatorLoop {
	t.Helper()
	cfg.Git.ProjectDir = p.dir
	cfg.Git.WorkDir = p.dir
	gm := git.NewStub(cfg.Git)
	if cfg.Backend == nil {
		cfg.Backend = &testutil.StubBackend{Remaining: 1, Total: 1}
	}
	loopCfg := Config{
		Dirs: workctx.WorkContext{
			ProjectDir: p.dir,
			WorkDir:    p.dir,
			RalphDir:   filepath.Join(p.dir, ".ralph"),
			PromptsDir: filepath.Join(p.dir, "prompts"),
		},
		MaxIterations: 1,
		CallsPerHour:  80,
	}
	logger := logging.NewWithWriter(io.Discard)
	mods := Modules{
		State:        p.state,
		Git:          gm,
		TaskBackend:  cfg.Backend,
		Logger:       logger,
		Connectivity: onlineStubConnectivity(),
		Runner:       cfg.Runner,
		Verifier: newTestVerifier(t, loopCfg, logger, verifierTestStubs{
			newRunner:     newStubFixRunners(cfg.FixRunners),
			queryResponse: approveVerdict("matches the bead"),
		}),
	}
	if cfg.HasSimulator {
		mods.Simulator = simulator.NewStub(simulator.StubConfig{})
	}
	l := New(loopCfg, mods)
	if cfg.HasSimulator && l.simulatorScreenshotDir() != p.screenshotDir {
		t.Fatalf("the loop names screenshot directory %s, the test assumed %s", l.simulatorScreenshotDir(), p.screenshotDir)
	}
	return simulatorLoop{loop: l, git: gm}
}

func saveScreenshot(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func changedCompletion(report *claude.SimulatorReport) simulatorReportInput {
	return simulatorReportInput{
		completion: claude.Completion{Outcome: claude.OutcomeChanged, Summary: "done", SessionID: "session-1", Simulator: report},
		workDir:    "/wt",
		model:      "sonnet",
	}
}

// The pull request is only as useful as the report behind it. A result that
// says nothing about the simulator is not accepted as it stands: the agent is
// sent back, in the session that did the work, and the report it returns is
// the one that goes on the pull request.
func TestAcceptSimulatorReport_EmptyReport_SendsAgentBackAndTakesItsAnswer(t *testing.T) {
	var runs []claude.RunConfig
	project := newSimulatorProject(t)
	shot := saveScreenshot(t, project.screenshotDir, "rest.png", "png")
	completed := &claude.SimulatorReport{
		Seen:       []claude.SimulatorSighting{{What: "Started a rest; the finish time held", Screenshot: shot}},
		TestedOnly: []string{"The Lock Screen card"},
	}
	sl := project.newLoop(t, simulatorLoopConfig{HasSimulator: true, FixRunners: sequencedRunnerConfig{
		Results: []claude.Result{{Completed: true, SessionID: "session-1", Simulator: completed}},
		Runs:    &runs,
	}})

	report, ok, skipReason := sl.loop.acceptSimulatorReport(context.Background(), changedCompletion(&claude.SimulatorReport{}))

	if !ok || skipReason != "" {
		t.Fatalf("expected the completed report to be accepted, got ok=%v skipReason=%q", ok, skipReason)
	}
	if len(runs) != 1 {
		t.Fatalf("expected the agent to be sent back exactly once, got %d runs", len(runs))
	}
	if runs[0].ResumeSessionID != "session-1" {
		t.Errorf("sent back in session %q, want the iteration's own session-1", runs[0].ResumeSessionID)
	}
	if runs[0].Schema != claude.SimulatorCompletionSchema {
		t.Error("the resumed session was not asked for a simulator report")
	}
	if !strings.Contains(runs[0].Prompt, "seen, tested_only and untried are all empty") {
		t.Errorf("the message does not name what is missing: %q", runs[0].Prompt)
	}
	if report == nil || len(report.Seen) != 1 || report.Seen[0].Screenshot != shot {
		t.Errorf("expected the report the agent returned after being sent back, got %+v", report)
	}
}

// A sighting is evidence only if its screenshot exists. One that names a file
// that is not there sends the agent back with that path, and if the report is
// still incomplete the task is skipped for triage rather than sent back again
// or shipped with a claim nothing backs.
func TestAcceptSimulatorReport_MissingScreenshot_SentBackOnceThenSkipped(t *testing.T) {
	var runs []claude.RunConfig
	project := newSimulatorProject(t)
	missing := filepath.Join(project.screenshotDir, "never-taken.png")
	unbacked := &claude.SimulatorReport{
		Seen: []claude.SimulatorSighting{{What: "Opened the sheet", Screenshot: missing}},
	}
	sl := project.newLoop(t, simulatorLoopConfig{HasSimulator: true, FixRunners: sequencedRunnerConfig{
		Results: []claude.Result{{Completed: true, SessionID: "session-1", Simulator: unbacked}},
		Runs:    &runs,
	}})

	report, ok, skipReason := sl.loop.acceptSimulatorReport(context.Background(), changedCompletion(unbacked))

	if ok || report != nil {
		t.Fatalf("expected the unbacked report to be rejected, got ok=%v report=%+v", ok, report)
	}
	if len(runs) != 1 {
		t.Fatalf("expected the agent to be sent back exactly once, got %d runs", len(runs))
	}
	if !strings.Contains(runs[0].Prompt, missing) {
		t.Errorf("the message does not name the missing screenshot %s: %q", missing, runs[0].Prompt)
	}
	if !strings.Contains(skipReason, missing) {
		t.Errorf("skip reason should say what is still missing, got %q", skipReason)
	}
}

// A screenshot saved outside ralph's directory would outlive the pull
// request, so it counts as missing even though the file exists.
func TestCheckSimulatorReport_ScreenshotOutsideTheDirectoryIsAGap(t *testing.T) {
	dir := t.TempDir()
	elsewhere := saveScreenshot(t, t.TempDir(), "rest.png", "png")

	_, gaps := checkSimulatorReport(&claude.SimulatorReport{
		Seen: []claude.SimulatorSighting{{What: "Started a rest", Screenshot: elsewhere}},
	}, dir)

	if len(gaps) != 1 || !strings.Contains(gaps[0], elsewhere) {
		t.Errorf("expected one gap naming %s, got %q", elsewhere, gaps)
	}
}

// A complete report costs nothing extra: no session is resumed. A file name
// given relative to the screenshot directory is resolved against it.
func TestAcceptSimulatorReport_CompleteReport_AcceptedWithoutSendingBack(t *testing.T) {
	var runs []claude.RunConfig
	project := newSimulatorProject(t)
	shot := saveScreenshot(t, project.screenshotDir, "rest.png", "png")
	sl := project.newLoop(t, simulatorLoopConfig{HasSimulator: true, FixRunners: sequencedRunnerConfig{Runs: &runs}})

	report, ok, _ := sl.loop.acceptSimulatorReport(context.Background(), changedCompletion(&claude.SimulatorReport{
		Seen:    []claude.SimulatorSighting{{What: "Started a rest", Screenshot: "rest.png"}},
		Untried: []string{"The haptic"},
	}))

	if !ok || len(runs) != 0 {
		t.Fatalf("expected acceptance with no resumed session, got ok=%v runs=%d", ok, len(runs))
	}
	if report.Seen[0].Screenshot != shot {
		t.Errorf("screenshot path = %q, want it resolved to %q", report.Seen[0].Screenshot, shot)
	}
}

// Projects without a simulator are untouched: their agents are given today's
// schema, return no report, and are never sent back for one.
func TestAcceptSimulatorReport_ProjectWithoutSimulator_NothingRequired(t *testing.T) {
	var runs []claude.RunConfig
	sl := newSimulatorProject(t).newLoop(t, simulatorLoopConfig{FixRunners: sequencedRunnerConfig{Runs: &runs}})

	report, ok, skipReason := sl.loop.acceptSimulatorReport(context.Background(), changedCompletion(nil))

	if !ok || report != nil || skipReason != "" || len(runs) != 0 {
		t.Errorf("expected plain acceptance, got ok=%v report=%+v skipReason=%q runs=%d", ok, report, skipReason, len(runs))
	}
}

// The schema is what makes the report required rather than requested. A
// project with a simulator gives its iteration agent the schema that demands
// the report; every other project gives exactly the schema it always has.
func TestLoop_IterationAgentSchema_RequiresSimulatorReportOnlyWithASimulator(t *testing.T) {
	for _, tc := range []struct {
		name         string
		hasSimulator bool
		want         string
	}{
		{"project with a simulator", true, claude.SimulatorCompletionSchema},
		{"project without one", false, claude.CompletionSchema},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs []claude.RunConfig
			sl := newSimulatorProject(t).newLoop(t, simulatorLoopConfig{
				HasSimulator: tc.hasSimulator,
				Runner:       newSequencedRunner(sequencedRunnerConfig{Results: []claude.Result{{}}, Runs: &runs}),
				Backend: &testutil.MutableBackend{StubBackend: testutil.StubBackend{
					Remaining: 1, Total: 1, NextTask: "task A", NextID: "ralph-aaa", BackendLabel: "beads",
				}},
			})

			_ = sl.loop.Run(context.Background())

			if len(runs) == 0 {
				t.Fatal("the iteration agent never ran")
			}
			if runs[0].Schema != tc.want {
				t.Errorf("iteration agent schema = %q, want %q", runs[0].Schema, tc.want)
			}
		})
	}
}

// screenshotTakingAgentConfig describes an iteration agent that saves
// screenshots while it works and then returns Result as its completion.
type screenshotTakingAgentConfig struct {
	// Screenshots maps each path the agent saves to its content.
	Screenshots map[string]string
	Result      claude.Result
}

type screenshotTakingAgent struct {
	cfg screenshotTakingAgentConfig
}

func newScreenshotTakingAgent(cfg screenshotTakingAgentConfig) *screenshotTakingAgent {
	return &screenshotTakingAgent{cfg: cfg}
}

// Run saves the screenshots and, like the real runner, hands the completion
// to the caller's OnComplete, which decides whether it stands.
func (a *screenshotTakingAgent) Run(cfg claude.RunConfig) (claude.Result, error) {
	for path, content := range a.cfg.Screenshots {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return claude.Result{}, err
		}
	}
	result := a.cfg.Result
	if cfg.OnComplete != nil {
		result.OnCompleteUsed = true
		accepted := cfg.OnComplete(claude.Completion{
			Outcome:   claude.OutcomeChanged,
			Summary:   result.Summary,
			SessionID: result.SessionID,
			Simulator: result.Simulator,
		})
		result.Completed = accepted
		result.VerificationFailed = !accepted
	}
	return result, nil
}

func (a *screenshotTakingAgent) StopStreaming() {}

func (a *screenshotTakingAgent) InjectMessage(string) error { return nil }

// The life of a screenshot, in order: the agent saves it in the directory
// ralph named, its result is accepted, the screenshot is handed to Ship while
// it is still on disk (so it can go up with the pull request), and only then
// is the local copy removed. The published content proves the file existed
// when Ship ran; the missing directory proves nothing is kept afterwards.
func TestLoop_SimulatorScreenshots_ShippedWithThePullRequestThenRemoved(t *testing.T) {
	backend := &testutil.TrackingBackend{MutableBackend: testutil.MutableBackend{StubBackend: testutil.StubBackend{
		Remaining: 1, Total: 1, NextTask: "Hold the finish time during a rest", NextID: "ralph-sim1", BackendLabel: "beads",
	}}}
	project := newSimulatorProject(t)
	shot := filepath.Join(project.screenshotDir, "rest.png")
	sl := project.newLoop(t, simulatorLoopConfig{
		HasSimulator: true,
		Backend:      backend,
		Git: git.StubRepoConfig{
			HeadRev:          "before",
			DiffFullResult:   "diff --git a/x b/x",
			LogOnelineResult: "abc123 hold the finish time",
			Ship:             git.ShipResult{PRNumber: 42, PRURL: "https://github.com/acme/app/pull/42"},
		},
		Runner: newScreenshotTakingAgent(screenshotTakingAgentConfig{
			Screenshots: map[string]string{shot: "the rest screen"},
			Result: claude.Result{
				Completed: true,
				Summary:   "Held the finish time",
				SessionID: "session-1",
				Simulator: &claude.SimulatorReport{
					Seen:       []claude.SimulatorSighting{{What: "Started a rest; the finish time held", Screenshot: shot}},
					TestedOnly: []string{"The Lock Screen card"},
					Untried:    []string{"The haptic"},
				},
			},
		}),
	})
	_ = sl.loop.Run(context.Background())

	inspector := sl.git.(git.StubInspector)
	published := inspector.GetPublishedScreenshots()
	if got := string(published["ralph-sim1/rest.png"]); got != "the rest screen" {
		t.Fatalf("screenshot published with the pull request = %q, want the agent's file (published: %v)", got, published)
	}
	evidence := inspector.GetShippedSimulatorEvidence()
	if evidence == nil || len(evidence.TestedOnly) != 1 || len(evidence.Untried) != 1 {
		t.Errorf("expected the tested-only and untried lists to reach the pull request, got %+v", evidence)
	}
	if _, err := os.Stat(project.screenshotDir); !os.IsNotExist(err) {
		t.Errorf("the screenshot directory still exists after the pull request was created (stat err: %v)", err)
	}
}
