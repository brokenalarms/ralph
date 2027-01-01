package loop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/prompt"
	"github.com/brokenalarms/ralph/internal/verifier"
)

// simulatorReportIncompleteTemplate is the message sent to an iteration
// session whose simulator report has gaps.
const simulatorReportIncompleteTemplate = "simulator-report-incomplete.md"

// simulatorScreenshotDir is where the current iteration's agent saves the
// screenshots its simulator report cites. It holds files only between an
// agent run and the pull request that files them.
func (l *Loop) simulatorScreenshotDir() string {
	return filepath.Join(l.cfg.Dirs.RalphDir, "simulator-screenshots")
}

// completionSchema is the schema the iteration agent's result must conform
// to: on a project with an iOS Simulator it also requires the simulator report.
func (l *Loop) completionSchema() string {
	if l.simulator == nil {
		return claude.CompletionSchema
	}
	return claude.SimulatorCompletionSchema
}

// promptSimulator is the simulator as the agent's prompt describes it, with
// the directory its screenshots go in.
func (l *Loop) promptSimulator() prompt.Simulator {
	sim := l.cfg.Simulator
	if l.simulator != nil {
		sim.ScreenshotDir = l.simulatorScreenshotDir()
	}
	return sim
}

// resetSimulatorScreenshots gives the coming agent run an empty screenshot
// directory, so nothing a previous run saved can be cited by this one.
func (l *Loop) resetSimulatorScreenshots() {
	if l.simulator == nil {
		return
	}
	dir := l.simulatorScreenshotDir()
	err := os.RemoveAll(dir)
	if err == nil {
		err = os.MkdirAll(dir, 0o755)
	}
	if err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Loop, Level: logging.Warn}, "Simulator: could not prepare the screenshot directory %s: %v", dir, err)
	}
}

// discardSimulatorScreenshots removes the screenshot directory. Once a pull
// request carries the screenshots, no copy is kept on this machine.
func (l *Loop) discardSimulatorScreenshots() {
	if l.simulator == nil {
		return
	}
	if err := os.RemoveAll(l.simulatorScreenshotDir()); err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Loop, Level: logging.Warn}, "Simulator: could not remove the screenshot directory: %v", err)
	}
}

// checkSimulatorReport returns report with every screenshot path made
// absolute, and what the report is missing: it says nothing at all, or a
// sighting's screenshot is not a file in dir.
func checkSimulatorReport(report *claude.SimulatorReport, dir string) (*claude.SimulatorReport, []string) {
	if report.Empty() {
		return nil, []string{"seen, tested_only and untried are all empty"}
	}
	checked := &claude.SimulatorReport{TestedOnly: report.TestedOnly, Untried: report.Untried}
	var gaps []string
	for i, sighting := range report.Seen {
		path := sighting.Screenshot
		if path != "" && !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		switch {
		case path == "":
			gaps = append(gaps, fmt.Sprintf("seen[%d] (%s) names no screenshot", i, sighting.What))
		case !isFile(path):
			gaps = append(gaps, fmt.Sprintf("seen[%d] (%s): there is no file at %s", i, sighting.What, path))
		case !isInDir(path, dir):
			gaps = append(gaps, fmt.Sprintf("seen[%d] (%s): %s is not in %s", i, sighting.What, path, dir))
		}
		checked.Seen = append(checked.Seen, claude.SimulatorSighting{What: sighting.What, Screenshot: path})
	}
	return checked, gaps
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// isInDir compares resolved paths, since an agent may name a file through a
// different symlink than ralph does (/tmp and /private/tmp on macOS).
func isInDir(path, dir string) bool {
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(resolvedDir, resolvedPath)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// simulatorReportInput is the iteration run whose completion carries the
// simulator report.
type simulatorReportInput struct {
	completion claude.Completion
	workDir    string
	rawLogPath string
	model      string
	effort     string
}

// acceptSimulatorReport decides whether a completed iteration's simulator
// report can go on the pull request. An incomplete report sends the agent
// back once, in its own session, with what is missing; the report it then
// returns is the one judged.
//
// ok is false when the completion must be rejected, with skipReason set when
// the task should be skipped rather than retried. A project without a
// simulator has no report and is always accepted.
func (l *Loop) acceptSimulatorReport(ctx context.Context, in simulatorReportInput) (report *claude.SimulatorReport, ok bool, skipReason string) {
	if l.simulator == nil {
		return nil, true, ""
	}
	dir := l.simulatorScreenshotDir()
	report, gaps := checkSimulatorReport(in.completion.Simulator, dir)
	if len(gaps) == 0 {
		return report, true, ""
	}

	missing := strings.Join(gaps, "; ")
	if in.completion.SessionID == "" {
		return nil, false, "Simulator report incomplete and the agent's session cannot be resumed to complete it: " + missing
	}
	l.logger.Emit(logging.Opts{Domain: logging.Loop, Level: logging.Warn}, "Simulator report incomplete — sending the agent back: %s", missing)
	result := l.verifier.ResumeIterationAgent(verifier.ResumeInput{
		Ctx:         ctx,
		SessionID:   in.completion.SessionID,
		Model:       in.model,
		Effort:      in.effort,
		FailureKind: "incomplete simulator report",
		WorkDir:     in.workDir,
		RawLogPath:  in.rawLogPath,
		Schema:      claude.SimulatorCompletionSchema,
		Template:    simulatorReportIncompleteTemplate,
		Vars: map[string]string{
			"{{GAPS}}":           "- " + strings.Join(gaps, "\n- "),
			"{{SCREENSHOT_DIR}}": dir,
		},
	})
	if !result.Completed {
		return nil, false, ""
	}
	report, gaps = checkSimulatorReport(result.Simulator, dir)
	if len(gaps) > 0 {
		return nil, false, "Simulator report still incomplete after the agent was sent back once: " + strings.Join(gaps, "; ")
	}
	return report, true, ""
}

// simulatorEvidence converts an accepted report into the data the git module
// files on the pull request.
func simulatorEvidence(report *claude.SimulatorReport) *git.SimulatorEvidence {
	if report == nil {
		return nil
	}
	evidence := &git.SimulatorEvidence{TestedOnly: report.TestedOnly, Untried: report.Untried}
	for _, sighting := range report.Seen {
		evidence.Seen = append(evidence.Seen, git.SimulatorSighting{What: sighting.What, Screenshot: sighting.Screenshot})
	}
	return evidence
}
