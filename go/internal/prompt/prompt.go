package prompt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// TaskBackend selects which execution instructions template to use.
type TaskBackend string

const (
	BackendBD TaskBackend = "bd"
)

// Vars holds all substitution values for prompt template assembly.
// Field names are neutral — the prompt module doesn't care whether the
// task list comes from beads, files, or any other backend.
type Vars struct {
	PromptsDir     string
	ProjectDir     string
	WorkDir        string
	RalphDir       string
	PlanFile       string
	TaskPrompt     string
	AttemptHistory string
	TestStatus     string
	TasksContext   string
	TaskBackend    TaskBackend
	Simulator      Simulator
}

// Simulator is the iOS Simulator the loop started for this project. The zero
// value means the project has none, and the prompt then says nothing about
// simulators.
type Simulator struct {
	Name     string
	UDID     string
	BundleID string
	// RalphBin is the path of the running ralph binary, whose `sim`
	// subcommand is how the agent drives the simulator.
	RalphBin string
	// ScreenshotDir is where the agent saves the screenshots its simulator
	// report cites; ralph files them on the pull request and empties it.
	ScreenshotDir string
}

const simulatorTemplate = "ios-simulator.md"

// simulatorInstructions returns the simulator section, or "" for a project
// with no simulator, without reading the template.
func simulatorInstructions(v Vars) (string, error) {
	if v.Simulator.UDID == "" {
		return "", nil
	}
	tmpl, err := readTemplate(v.PromptsDir, simulatorTemplate)
	if err != nil {
		return "", err
	}
	r := strings.NewReplacer(
		"{{SIMULATOR_NAME}}", v.Simulator.Name,
		"{{SIMULATOR_UDID}}", v.Simulator.UDID,
		"{{IOS_BUNDLE_ID}}", v.Simulator.BundleID,
		"{{RALPH_BIN}}", v.Simulator.RalphBin,
		"{{SCREENSHOT_DIR}}", v.Simulator.ScreenshotDir,
	)
	return "\n" + r.Replace(tmpl), nil
}

// sharedFragments maps each placeholder to the template file that is the one
// statement of a rule several prompts need: reuse-guide.md for how to judge
// existing code that comes close, dead-code.md for what counts as dead code
// and what a removal must take with it.
var sharedFragments = []struct {
	placeholder string
	file        string
}{
	{"{{REUSE_GUIDE}}", "reuse-guide.md"},
	{"{{DEAD_CODE_RULE}}", "dead-code.md"},
}

// WithSharedFragments returns text with each shared fragment in place of its
// placeholder, so the agents that write code, the verifier that reviews it and
// the task manager that audits it work from the same words. A fragment file is
// read only when text holds its placeholder.
func WithSharedFragments(promptsDir, text string) (string, error) {
	for _, f := range sharedFragments {
		if !strings.Contains(text, f.placeholder) {
			continue
		}
		fragment, err := readTemplate(promptsDir, f.file)
		if err != nil {
			return "", err
		}
		text = strings.ReplaceAll(text, f.placeholder, strings.TrimSpace(fragment))
	}
	return text, nil
}

// readWithSharedFragments returns the named template with the shared
// fragments filled in.
func readWithSharedFragments(promptsDir, name string) (string, error) {
	text, err := readTemplate(promptsDir, name)
	if err != nil {
		return "", err
	}
	return WithSharedFragments(promptsDir, text)
}

// BuildPrompt assembles the execution prompt from template files and
// substitutes all {{VARIABLE}} placeholders. Matches ralph.sh build_prompt.
func BuildPrompt(v Vars) (string, error) {
	shared, err := readWithSharedFragments(v.PromptsDir, "shared.md")
	if err != nil {
		return "", err
	}
	internal, err := readTemplate(v.PromptsDir, "internal.md")
	if err != nil {
		return "", err
	}
	reflection, err := readTemplate(v.PromptsDir, "reflection.md")
	if err != nil {
		return "", err
	}
	signal, err := readTemplate(v.PromptsDir, "signal.md")
	if err != nil {
		return "", err
	}
	feedback, err := readTemplate(v.PromptsDir, "feedback.md")
	if err != nil {
		return "", err
	}

	simulator, err := simulatorInstructions(v)
	if err != nil {
		return "", err
	}

	result := shared + "\n" + internal + simulator + "\n" + reflection + "\n" + signal + "\n" + feedback

	taskInstructions, err := executionInstructions(v)
	if err != nil {
		return "", err
	}
	result = strings.ReplaceAll(result, "{{TASK_INSTRUCTIONS}}", taskInstructions)

	attemptSection := ""
	if v.AttemptHistory != "" {
		attemptSection = "\n" + v.AttemptHistory
	}

	r := strings.NewReplacer(
		"{{PROJECT_DIR}}", v.ProjectDir,
		"{{WORK_DIR}}", v.WorkDir,
		"{{RALPH_DIR}}", v.RalphDir,
		"{{PLAN_FILE}}", v.PlanFile,
		"{{TASK_PROMPT}}", v.TaskPrompt,
		"{{ATTEMPT_HISTORY}}", attemptSection,
		"{{TEST_STATUS}}", v.TestStatus,
		// {{BEADS_CONTEXT}} is the template placeholder name; the Go field
		// is neutralized to TasksContext but the template token stays for
		// backwards compatibility with existing prompt template files.
		"{{BEADS_CONTEXT}}", v.TasksContext,
	)
	return r.Replace(result), nil
}

// executionInstructions returns the bd execution template content.
func executionInstructions(v Vars) (string, error) {
	return readTemplate(v.PromptsDir, "execution-bd.md")
}

// TaskManagerPromptInput carries the inputs of BuildTaskManagerPrompt.
// WorkDir is the concrete session worktree the task session is anchored to
// (e.g. .ralph/worktrees/ralph-task-*) — substituted into {{WORKTREE_DIR}} so
// the prompt names the actual assigned directory instead of only the generic
// ".ralph/worktrees/" wording. StartupContext is the pre-loaded output of bd
// list/ready — injected so the task manager can present the summary without
// making tool calls.
type TaskManagerPromptInput struct {
	PromptsDir     string
	ProjectDir     string
	WorkDir        string
	RalphDir       string
	StartupContext string
	// IOSSimulator says the project switched on the loop's iOS Simulator
	// support, so the task manager is told what every loop agent already has.
	IOSSimulator bool
}

const taskManagerSimulatorTemplate = "task-manager-ios-simulator.md"

// BuildTaskManagerPrompt assembles the system prompt for the interactive
// task manager pane, substituting project, worktree, and ralph directory
// paths.
func BuildTaskManagerPrompt(in TaskManagerPromptInput) (string, error) {
	tmpl, err := readWithSharedFragments(in.PromptsDir, "task-manager.md")
	if err != nil {
		return "", err
	}
	if in.IOSSimulator {
		simulator, err := readTemplate(in.PromptsDir, taskManagerSimulatorTemplate)
		if err != nil {
			return "", err
		}
		tmpl += "\n" + simulator
	}
	beadCreation, err := readWithSharedFragments(in.PromptsDir, "bead-creation.md")
	if err != nil {
		return "", err
	}
	r := strings.NewReplacer(
		"{{PROJECT_DIR}}", in.ProjectDir,
		"{{WORKTREE_DIR}}", in.WorkDir,
		"{{RALPH_DIR}}", in.RalphDir,
		"{{STARTUP_CONTEXT}}", in.StartupContext,
	)
	return r.Replace(tmpl + "\n" + beadCreation), nil
}

type ReviewPromptInput struct {
	PromptsDir  string
	ProjectDir  string
	RalphDir    string
	Reflections string
}

// BuildReviewPrompt assembles the system prompt for the interactive review
// session, combining the shared quality standards with the code style guide,
// post-mortem reflection analysis, and shared bead creation guidance.
func BuildReviewPrompt(in ReviewPromptInput) (string, error) {
	shared, err := readWithSharedFragments(in.PromptsDir, "shared.md")
	if err != nil {
		return "", err
	}
	style, err := readTemplate(in.PromptsDir, "style-guide.md")
	if err != nil {
		return "", err
	}
	beadCreation, err := readWithSharedFragments(in.PromptsDir, "bead-creation.md")
	if err != nil {
		return "", err
	}

	review, err := reviewInstructions(in.PromptsDir, in.ProjectDir, in.RalphDir, style, in.Reflections)
	if err != nil {
		return "", err
	}

	tmpl := shared + "\n" + review + "\n" + beadCreation
	return tmpl, nil
}

// reviewInstructions loads prompts/review.md and substitutes the project
// context, style guide, and reflection content into it. Falls back to a
// status note when no reflections are available.
func reviewInstructions(promptsDir, projectDir, ralphDir, style, reflections string) (string, error) {
	reflectionSection := "No reflections found — skip reflection analysis and focus on test audit and refactor opportunities."
	if reflections != "" {
		reflectionSection = reflections
	}

	tmpl, err := readTemplate(promptsDir, "review.md")
	if err != nil {
		return "", err
	}

	r := strings.NewReplacer(
		"{{PROJECT_DIR}}", projectDir,
		"{{RALPH_DIR}}", ralphDir,
		"{{STYLE_GUIDE}}", style,
		"{{REFLECTIONS}}", reflectionSection,
	)
	return r.Replace(tmpl), nil
}

func readTemplate(dir, name string) (string, error) {
	path := filepath.Join(dir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("prompt template not found: %s", path)
	}
	return string(data), nil
}
