package prompt

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// promptsDir returns the absolute path to the embedded prompts directory.
// Tests read the real template files so they stay in sync with the actual prompts.
func promptsDir(t *testing.T) string {
	t.Helper()
	// go/internal/prompt/ → go/cmd/ralph/prompts/
	dir, err := filepath.Abs(filepath.Join("..", "..", "cmd", "ralph", "prompts"))
	if err != nil {
		t.Fatalf("resolve prompts dir: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("prompts directory not found at %s", dir)
	}
	return dir
}

func testVars(t *testing.T) Vars {
	t.Helper()
	return Vars{
		PromptsDir:  promptsDir(t),
		ProjectDir:  "/tmp/project",
		WorkDir:     "/tmp/project/worktree",
		RalphDir:    "/tmp/project/.ralph",
		PlanFile:    "/tmp/project/.ralph/plan.md",
		TaskPrompt:  "Fix auth",
		TaskBackend: BackendBD,
	}
}

func readPromptFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return string(data)
}

var placeholderPattern = regexp.MustCompile(`\{\{[A-Z_]+\}\}`)

// assertIncludesFragment fails unless every non-blank, placeholder-free line
// of the named template file appears in the assembled prompt. Lines holding a
// placeholder are skipped because substitution rewrites them.
func assertIncludesFragment(t *testing.T, result, dir, name string) {
	t.Helper()
	for _, line := range strings.Split(readPromptFile(t, dir, name), "\n") {
		if strings.TrimSpace(line) == "" || placeholderPattern.MatchString(line) {
			continue
		}
		if !strings.Contains(result, line) {
			t.Fatalf("assembled prompt is missing a line of %s: %q", name, line)
		}
	}
}

// assertIncludesFragmentOnce fails unless the named fragment appears in the
// assembled prompt, and its first line exactly once, so a rule with one home
// is not handed to an agent twice.
func assertIncludesFragmentOnce(t *testing.T, result, dir, name string) {
	t.Helper()
	assertIncludesFragment(t, result, dir, name)
	first := strings.SplitN(strings.TrimSpace(readPromptFile(t, dir, name)), "\n", 2)[0]
	if n := strings.Count(result, first); n != 1 {
		t.Fatalf("assembled prompt holds %s %d times, want once", name, n)
	}
}

func assertNoPlaceholdersFrom(t *testing.T, result, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		for _, placeholder := range placeholderPattern.FindAllString(readPromptFile(t, dir, name), -1) {
			if strings.Contains(result, placeholder) {
				t.Errorf("prompt still contains unsubstituted %s from %s", placeholder, name)
			}
		}
	}
}

// Proves: all template variables are substituted with actual values and
// no raw {{VARIABLE}} placeholders remain in the output.
func TestBuildPrompt_VariablesSubstituted(t *testing.T) {
	v := testVars(t)
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	for _, want := range []string{v.WorkDir, v.RalphDir} {
		if !strings.Contains(result, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
	assertNoPlaceholdersFrom(t, result, v.PromptsDir,
		"shared.md", "internal.md", "reflection.md", "signal.md", "feedback.md", "execution-bd.md")
}

// Proves: the assembled prompt includes the execution instructions and the
// task content itself.
func TestBuildPrompt_IncludesTaskContent(t *testing.T) {
	v := testVars(t)
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	assertIncludesFragment(t, result, v.PromptsDir, "execution-bd.md")
	if !strings.Contains(result, v.TaskPrompt) {
		t.Error("prompt missing task content")
	}
}

// Proves: the shared quality standards preamble is included in the prompt.
func TestBuildPrompt_IncludesSharedPrompt(t *testing.T) {
	v := testVars(t)
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	assertIncludesFragment(t, result, v.PromptsDir, "shared.md")
}

// Proves: the agent that writes code gets the reuse guide itself, not the
// placeholder that marks where it goes.
func TestBuildPrompt_IncludesReuseGuide(t *testing.T) {
	v := testVars(t)
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	assertIncludesFragment(t, result, v.PromptsDir, "reuse-guide.md")
}

// Proves: the agent that writes code is told, once, that tests are not
// callers and that a removal's orphans in any file are part of its task.
func TestBuildPrompt_IncludesDeadCodeRule(t *testing.T) {
	v := testVars(t)
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	assertIncludesFragmentOnce(t, result, v.PromptsDir, "dead-code.md")
}

// Proves: a retried task's attempt history reaches the agent verbatim.
func TestBuildPrompt_IncludesAttemptHistory(t *testing.T) {
	v := testVars(t)
	v.AttemptHistory = "## Previous attempts on this task\n### Attempt 1\nSummary: broke it\nChanges: none\nAnalysis: warn:stuck\n"
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}
	if !strings.Contains(result, v.AttemptHistory) {
		t.Error("prompt missing attempt history content")
	}
}

// Proves: a fresh task's prompt carries no attempt history — the placeholder
// collapses to nothing rather than leaking through or leaving stale content.
func TestBuildPrompt_OmitsAttemptHistoryForFreshTask(t *testing.T) {
	v := testVars(t)
	withHistory := v
	withHistory.AttemptHistory = "ATTEMPT_HISTORY_MARKER"

	fresh, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}
	retried, err := BuildPrompt(withHistory)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	if strings.Contains(fresh, "{{ATTEMPT_HISTORY}}") {
		t.Error("prompt still contains unsubstituted {{ATTEMPT_HISTORY}}")
	}
	if got := strings.Replace(retried, "\n"+withHistory.AttemptHistory, "", 1); got != fresh {
		t.Error("fresh-task prompt should equal the retried prompt with the attempt history removed")
	}
}

// Proves: the assembled prompt includes the post-task reflection instructions,
// pointing at the ralph state directory, so the agent writes a reflection file
// before finishing.
func TestBuildPrompt_IncludesReflection(t *testing.T) {
	v := testVars(t)
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	assertIncludesFragment(t, result, v.PromptsDir, "reflection.md")
	if !strings.Contains(result, v.RalphDir) {
		t.Error("prompt missing substituted ralph state directory")
	}
}

// Proves: tasks context is injected into the prompt when provided,
// giving the agent immediate awareness of project state at startup.
func TestBuildPrompt_TasksContextIncluded(t *testing.T) {
	v := testVars(t)
	v.TasksContext = "○ task-1 [● P1] - Fix auth\n✓ task-0 ● P1 - Bootstrap"
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}
	if !strings.Contains(result, v.TasksContext) {
		t.Error("prompt missing tasks context content")
	}
	if strings.Contains(result, "{{BEADS_CONTEXT}}") {
		t.Error("prompt still contains unsubstituted {{BEADS_CONTEXT}}")
	}
}

// Proves: no tasks context placeholder remains when context is empty.
func TestBuildPrompt_TasksContextEmpty(t *testing.T) {
	v := testVars(t)
	v.TasksContext = ""
	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}
	if strings.Contains(result, "{{BEADS_CONTEXT}}") {
		t.Error("prompt still contains unsubstituted {{BEADS_CONTEXT}}")
	}
}

// Proves: a missing template file returns an error naming the directory it
// looked in, so a misconfigured prompts path is diagnosable.
func TestBuildPrompt_MissingTemplateErrors(t *testing.T) {
	v := testVars(t)
	v.PromptsDir = "/nonexistent/path"
	_, err := BuildPrompt(v)
	if err == nil {
		t.Fatal("expected error for missing template")
	}
	if !strings.Contains(err.Error(), v.PromptsDir) {
		t.Errorf("error should name the prompts directory, got: %v", err)
	}
}

// Proves: iteration agents, which cannot run bd, are not sent bead-creation
// guidance.
func TestBuildPrompt_ExcludesBeadCreationGuidance(t *testing.T) {
	const marker = "BEAD_CREATION_MARKER"
	v := testVars(t)
	v.PromptsDir = t.TempDir()
	for _, name := range []string{"shared.md", "internal.md", "reflection.md", "signal.md", "feedback.md", "execution-bd.md"} {
		if err := os.WriteFile(filepath.Join(v.PromptsDir, name), []byte(name), 0o644); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(v.PromptsDir, "bead-creation.md"), []byte(marker), 0o644); err != nil {
		t.Fatalf("writing bead-creation.md: %v", err)
	}

	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}
	if strings.Contains(result, marker) {
		t.Error("iteration prompt must not include bead-creation.md content")
	}
}

// Proves: the internal instructions (which tell the agent rebased changes are
// the new baseline) are still assembled into the prompt alongside stale
// attempt history that claims something "regressed", so the history never
// displaces them.
func TestBuildPrompt_RebaseBaselineInstructionPresentWithStaleAttemptHistory(t *testing.T) {
	v := testVars(t)
	v.AttemptHistory = "## Previous attempts on this task\n" +
		"### Attempt 1\n" +
		"Summary: attempted to fix config.go but it regressed — status check broken\n" +
		"Changes: config.go 3 insertions\n" +
		"Analysis: warn:stuck\n"

	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	if !strings.Contains(result, v.AttemptHistory) {
		t.Error("test setup: stale attempt history should be present in prompt")
	}
	assertIncludesFragment(t, result, v.PromptsDir, "internal.md")
}

// Proves: BuildTaskManagerPrompt reads the task-manager.md template and
// substitutes PROJECT_DIR, WORKTREE_DIR and RALPH_DIR placeholders, so the
// task manager pane gets project-specific instructions.
func TestBuildTaskManagerPrompt(t *testing.T) {
	dir := promptsDir(t)
	projectDir := "/home/user/proj"
	worktreeDir := "/home/user/proj/.ralph/worktrees/session"
	ralphDir := "/home/user/proj/.ralph"
	result, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: dir, ProjectDir: projectDir, WorkDir: worktreeDir, RalphDir: ralphDir})
	if err != nil {
		t.Fatalf("BuildTaskManagerPrompt error: %v", err)
	}
	for _, want := range []string{projectDir, worktreeDir, ralphDir} {
		if !strings.Contains(result, want) {
			t.Errorf("result should contain substituted %q", want)
		}
	}
	assertIncludesFragment(t, result, dir, "task-manager.md")
	assertNoPlaceholdersFrom(t, result, dir, "task-manager.md", "bead-creation.md")
}

// Proves: the task manager, which writes each bead's Reuse section, works
// from the same reuse guide as the agent that builds it and the verifier that
// checks it, so the bead names a home to widen in the guide's own terms.
func TestBuildTaskManagerPrompt_IncludesReuseGuide(t *testing.T) {
	dir := promptsDir(t)
	result, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: dir, ProjectDir: "/proj", WorkDir: "/proj/.ralph/worktrees/session", RalphDir: "/proj/.ralph"})
	if err != nil {
		t.Fatalf("BuildTaskManagerPrompt error: %v", err)
	}

	assertIncludesFragment(t, result, dir, "reuse-guide.md")
}

// Proves: the task manager audits closures and writes corrective beads by
// the same dead-code rule the loop agent and the verifier work from, so it
// treats test-only code as dead and asks for its deletion.
func TestBuildTaskManagerPrompt_IncludesDeadCodeRule(t *testing.T) {
	dir := promptsDir(t)
	result, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: dir, ProjectDir: "/proj", WorkDir: "/proj/.ralph/worktrees/session", RalphDir: "/proj/.ralph"})
	if err != nil {
		t.Fatalf("BuildTaskManagerPrompt error: %v", err)
	}

	assertIncludesFragmentOnce(t, result, dir, "dead-code.md")
}

// Proves: BuildTaskManagerPrompt injects pre-loaded startup context into the
// prompt so the task manager can present the summary without running commands.
func TestBuildTaskManagerPrompt_InjectsStartupContext(t *testing.T) {
	dir := promptsDir(t)
	ctx := "$ bd list\nralph-abc  P1 bug  open  fix the widget"
	result, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: dir, ProjectDir: "/proj", WorkDir: "/proj/.ralph/worktrees/session", RalphDir: "/proj/.ralph", StartupContext: ctx})
	if err != nil {
		t.Fatalf("BuildTaskManagerPrompt error: %v", err)
	}
	if !strings.Contains(result, ctx) {
		t.Error("result should contain injected startup context")
	}
	if strings.Contains(result, "{{STARTUP_CONTEXT}}") {
		t.Error("result should not contain raw {{STARTUP_CONTEXT}} placeholder")
	}
}

// Proves: BuildTaskManagerPrompt returns an error when the template is missing.
func TestBuildTaskManagerPrompt_MissingTemplate(t *testing.T) {
	_, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: "/nonexistent/path", ProjectDir: "/proj", WorkDir: "/proj/.ralph/worktrees/session", RalphDir: "/proj/.ralph"})
	if err == nil {
		t.Fatal("expected error for missing task-manager.md template")
	}
}

// Proves: the task manager prompt includes the shared bead-creation guidance
// (which holds the task creation quality guidelines) so the task manager
// creates beads with detail sufficient for loop agents to execute.
func TestBuildTaskManagerPrompt_IncludesQualityGuidelines(t *testing.T) {
	dir := promptsDir(t)
	result, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: dir, ProjectDir: "/proj", WorkDir: "/proj/.ralph/worktrees/session", RalphDir: "/proj/.ralph"})
	if err != nil {
		t.Fatalf("BuildTaskManagerPrompt error: %v", err)
	}
	assertIncludesFragment(t, result, dir, "bead-creation.md")
}

// Proves: every {{WORKTREE_DIR}} reference in the task manager templates is
// replaced by the concrete session worktree path, so hands-on work is anchored
// to the actual assigned directory rather than one an agent must infer.
func TestTaskManagerPrompt_WorktreeSectionNamesConcretePath(t *testing.T) {
	dir := promptsDir(t)
	worktreeDir := "/proj/.ralph/worktrees/ralph-task-abc123"
	result, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: dir, ProjectDir: "/proj", WorkDir: worktreeDir, RalphDir: "/proj/.ralph"})
	if err != nil {
		t.Fatalf("BuildTaskManagerPrompt error: %v", err)
	}

	templates := readPromptFile(t, dir, "task-manager.md") + readPromptFile(t, dir, "bead-creation.md")
	want := strings.Count(templates, "{{WORKTREE_DIR}}")
	if want == 0 {
		t.Fatal("test setup: task manager templates should reference {{WORKTREE_DIR}}")
	}
	if got := strings.Count(result, worktreeDir); got != want {
		t.Errorf("worktree path appears %d times, want %d (one per {{WORKTREE_DIR}})", got, want)
	}
}

// Proves: BuildReviewPrompt assembles the shared quality standards, the
// refactor style guide and the review instructions, with the project
// directory substituted.
func TestBuildReviewPrompt(t *testing.T) {
	dir := promptsDir(t)
	projectDir := "/tmp/project"
	result, err := BuildReviewPrompt(ReviewPromptInput{PromptsDir: dir, ProjectDir: projectDir, RalphDir: "/tmp/project/.ralph", Reflections: "some reflections"})
	if err != nil {
		t.Fatalf("BuildReviewPrompt error: %v", err)
	}

	if !strings.Contains(result, projectDir) {
		t.Error("review prompt missing project directory")
	}
	for _, name := range []string{"shared.md", "reuse-guide.md", "style-guide.md", "review.md"} {
		assertIncludesFragment(t, result, dir, name)
	}
	assertIncludesFragmentOnce(t, result, dir, "dead-code.md")
	assertNoPlaceholdersFrom(t, result, dir, "shared.md", "review.md")
}

// Proves: BuildReviewPrompt returns an error when prompts directory is missing.
func TestBuildReviewPrompt_MissingTemplate(t *testing.T) {
	_, err := BuildReviewPrompt(ReviewPromptInput{PromptsDir: "/nonexistent", ProjectDir: "/tmp", RalphDir: "/tmp/.ralph"})
	if err == nil {
		t.Error("expected error for missing prompts directory")
	}
}

// Proves: BuildReviewPrompt includes the shared bead creation guidance so the
// review agent knows how to create well-formed beads.
func TestBuildReviewPrompt_IncludesBeadCreationGuidance(t *testing.T) {
	dir := promptsDir(t)
	result, err := BuildReviewPrompt(ReviewPromptInput{PromptsDir: dir, ProjectDir: "/tmp/project", RalphDir: "/tmp/project/.ralph"})
	if err != nil {
		t.Fatalf("BuildReviewPrompt error: %v", err)
	}
	assertIncludesFragment(t, result, dir, "bead-creation.md")
}

// Proves: the review prompt carries the task creation quality guidelines from
// bead-creation.md intact, so review-created beads meet the same bar as those
// from the task manager.
func TestBuildReviewPrompt_IncludesQualityGuidelines(t *testing.T) {
	dir := promptsDir(t)
	review, err := BuildReviewPrompt(ReviewPromptInput{PromptsDir: dir, ProjectDir: "/tmp/project", RalphDir: "/tmp/project/.ralph"})
	if err != nil {
		t.Fatalf("BuildReviewPrompt error: %v", err)
	}
	beadCreation, err := WithSharedFragments(dir, readPromptFile(t, dir, "bead-creation.md"))
	if err != nil {
		t.Fatalf("WithSharedFragments error: %v", err)
	}
	if !strings.Contains(review, beadCreation) {
		t.Error("review prompt should include bead-creation.md, with the reuse guide filled in, intact")
	}
}

// Proves: verify-ci.md keeps the placeholders the CI fix agent's prompt is
// assembled from, in the order the task, failed checks and log are presented.
func TestVerifyCIPrompt_PlaceholdersAndOrderingIntact(t *testing.T) {
	s := readPromptFile(t, promptsDir(t), "verify-ci.md")

	previous := -1
	for _, placeholder := range []string{"{{TASK_TITLE}}", "{{FAILED_CHECKS}}", "{{CI_LOG}}"} {
		idx := strings.Index(s, placeholder)
		if idx < 0 {
			t.Errorf("verify-ci.md missing placeholder %s", placeholder)
			continue
		}
		if idx < previous {
			t.Errorf("verify-ci.md placeholder %s is out of order", placeholder)
		}
		previous = idx
	}
}

// Proves: a project with no simulator gets a prompt built without the
// simulator template. The template is absent from this prompts directory, so
// a build that read it for a non-iOS project would fail here.
func TestBuildPrompt_NoSimulatorNeverReadsSimulatorTemplate(t *testing.T) {
	v := testVars(t)
	v.PromptsDir = t.TempDir()
	for _, name := range []string{"shared.md", "internal.md", "reflection.md", "signal.md", "feedback.md", "execution-bd.md"} {
		if err := os.WriteFile(filepath.Join(v.PromptsDir, name), []byte(name), 0o644); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}

	if _, err := BuildPrompt(v); err != nil {
		t.Fatalf("BuildPrompt without a simulator: %v", err)
	}
}

// Proves: an iOS project's agent is told which simulator is its own and how
// to drive it, with every placeholder of that section filled in.
func TestBuildPrompt_SimulatorSectionIncludedAndSubstituted(t *testing.T) {
	v := testVars(t)
	v.Simulator = Simulator{
		Name:     "ralph app",
		UDID:     "3A718357-FCCE-40CE-B10B-C171F3ACB554",
		BundleID: "com.example.app",
		RalphBin: "/opt/ralph/bin/ralph",
	}

	result, err := BuildPrompt(v)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}

	assertIncludesFragment(t, result, v.PromptsDir, simulatorTemplate)
	assertNoPlaceholdersFrom(t, result, v.PromptsDir, simulatorTemplate)
	for _, want := range []string{v.Simulator.Name, v.Simulator.UDID, v.Simulator.BundleID, v.Simulator.RalphBin} {
		if !strings.Contains(result, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

// Proves: the task manager of a project with no simulator gets its prompt
// without the simulator section. The section's template is absent from this
// prompts directory, so a build that read it would fail here.
func TestBuildTaskManagerPrompt_NoSimulatorNeverReadsSimulatorTemplate(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"task-manager.md", "bead-creation.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}

	if _, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: dir, ProjectDir: "/proj", WorkDir: "/proj/.ralph/worktrees/session", RalphDir: "/proj/.ralph"}); err != nil {
		t.Fatalf("BuildTaskManagerPrompt without a simulator: %v", err)
	}
}

// Proves: on an iOS project the task manager is told that loop agents already
// have a simulator. Seen on racktime's first run without it: the task manager
// planned to write a simulator check into every bead, then had to search
// ralph's own docs to learn the loop already provides one.
func TestBuildTaskManagerPrompt_SimulatorSectionIncludedAndSubstituted(t *testing.T) {
	dir := promptsDir(t)

	result, err := BuildTaskManagerPrompt(TaskManagerPromptInput{PromptsDir: dir, ProjectDir: "/proj", WorkDir: "/proj/.ralph/worktrees/session", RalphDir: "/proj/.ralph", IOSSimulator: true})
	if err != nil {
		t.Fatalf("BuildTaskManagerPrompt: %v", err)
	}

	assertIncludesFragment(t, result, dir, taskManagerSimulatorTemplate)
	assertNoPlaceholdersFrom(t, result, dir, taskManagerSimulatorTemplate)
}
