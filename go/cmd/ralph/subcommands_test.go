package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brokenalarms/ralph/internal/config"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/tasks"
	"github.com/brokenalarms/ralph/internal/testutil"
)

var errBDUnavailable = errors.New("bd unavailable")

// Proves: the `ralph feedback` subcommand routes note-append through the
// tasks backend (tasks.BD.AppendNotes) — it invokes `bd update <id>
// --append-notes <msg>` against a bd binary resolved from PATH, with no
// direct exec.Command call in this package.
func TestHandleSubcommand_Feedback_InvokesBDUpdateAppendNotes(t *testing.T) {
	bin := t.TempDir()
	logFile := filepath.Join(bin, "bd.log")
	script := "#!/bin/sh\necho \"$@\" >> " + logFile + "\n"
	if err := os.WriteFile(filepath.Join(bin, "bd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	dir := t.TempDir()
	ralphDir := filepath.Join(dir, ".ralph")
	if err := os.MkdirAll(ralphDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateJSON := `{"last_task_id": "ralph-abc"}`
	if err := os.WriteFile(filepath.Join(ralphDir, "state.json"), []byte(stateJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	log := logging.NewWithWriter(io.Discard)
	sub := config.Subcommand{Name: "feedback", Dir: dir, Args: []string{"please", "fix", "the", "tests"}}

	code := handleSubcommand(sub, log)
	if code != 0 {
		t.Fatalf("handleSubcommand(feedback) = %d, want 0", code)
	}

	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("expected bd to be invoked, log file missing: %v", err)
	}
	got := string(logged)
	if got != "update ralph-abc --append-notes please fix the tests\n" {
		t.Errorf("bd invocation = %q, want %q", got, "update ralph-abc --append-notes please fix the tests\n")
	}
}

// Proves: preloadTaskContext formats the backend's bd list and bd ready
// output as "$ bd list\n<output>" / "$ bd ready\n<output>" sections joined
// by a blank line, matching the format the task-manager prompt expects —
// unchanged from when this shelled out to bd directly.
func TestPreloadTaskContext_FormatsListAndReadyOutput(t *testing.T) {
	backend := &testutil.StubBackend{
		OpenList:  "ralph-abc: fix the thing",
		ReadyList: "ralph-xyz: ready task",
	}
	log := logging.NewWithWriter(io.Discard)

	got := preloadTaskContext(backend, taskStartupChecks{}, log)

	want := "$ bd list\nralph-abc: fix the thing\n\n$ bd ready\nralph-xyz: ready task"
	if got != want {
		t.Errorf("preloadTaskContext() = %q, want %q", got, want)
	}
}

// Proves: preloadTaskContext returns an empty string (no startup context)
// when the backend is unavailable, rather than propagating an error into
// the prompt — mirroring the old "bd not found, skip preload" behavior.
func TestPreloadTaskContext_ReturnsEmptyWhenBackendUnavailable(t *testing.T) {
	backend := &testutil.StubBackend{
		OpenListErr:  errBDUnavailable,
		ReadyListErr: errBDUnavailable,
	}
	log := logging.NewWithWriter(io.Discard)

	got := preloadTaskContext(backend, taskStartupChecks{}, log)

	if got != "" {
		t.Errorf("preloadTaskContext() = %q, want empty string", got)
	}
}

// Proves: preloadTaskContext skips a section whose backend call errored or
// returned empty output, but still includes the other section.
func TestPreloadTaskContext_SkipsFailedSection(t *testing.T) {
	backend := &testutil.StubBackend{
		OpenListErr: errBDUnavailable,
		ReadyList:   "ralph-xyz: ready task",
	}
	log := logging.NewWithWriter(io.Discard)

	got := preloadTaskContext(backend, taskStartupChecks{}, log)

	if strings.Contains(got, "bd list") {
		t.Errorf("expected no bd list section, got %q", got)
	}
	if !strings.Contains(got, "$ bd ready\nralph-xyz: ready task") {
		t.Errorf("expected bd ready section, got %q", got)
	}
}

// Proves: once the closure audit is due — here because the oldest unaudited
// loop closure has waited past the age threshold — preloadTaskContext adds a
// "$ audit-due" block listing every unaudited loop closure, old and new, so
// the task manager runs the audit without anyone asking for it.
func TestPreloadTaskContext_AppendsAuditDueWhenThresholdReached(t *testing.T) {
	now := time.Now()
	backend := &testutil.StubBackend{
		ClosedTasks: []tasks.ClosedTaskInfo{
			{ID: "ralph-abc", Title: "Fix the thing", Assignee: config.LoopAssignee, ClosedAt: now.Add(-1 * time.Hour)},
			{ID: "ralph-old", Title: "Waited long", Assignee: config.LoopAssignee, ClosedAt: now.Add(-tasks.AuditDueAge - time.Hour)},
			{ID: "ralph-self", Title: "Self work", Assignee: config.TaskAssignee, ClosedAt: now.Add(-1 * time.Hour)},
		},
	}
	log := logging.NewWithWriter(io.Discard)

	got := preloadTaskContext(backend, taskStartupChecks{}, log)

	if !strings.Contains(got, "$ audit-due") {
		t.Fatalf("expected an audit-due section, got %q", got)
	}
	if !strings.Contains(got, "ralph-abc") || !strings.Contains(got, "ralph-old") {
		t.Errorf("expected both unaudited loop closures listed, got %q", got)
	}
	if strings.Contains(got, "ralph-self") {
		t.Errorf("expected self-work closures excluded, got %q", got)
	}
}

// Proves: below both thresholds preloadTaskContext leaves the audit out, so
// the task manager neither runs nor mentions it until there is enough to
// look at together.
func TestPreloadTaskContext_OmitsAuditDueBelowThresholds(t *testing.T) {
	backend := &testutil.StubBackend{
		ClosedTasks: []tasks.ClosedTaskInfo{
			{ID: "ralph-abc", Title: "Fix the thing", Assignee: config.LoopAssignee, ClosedAt: time.Now().Add(-1 * time.Hour)},
		},
	}
	log := logging.NewWithWriter(io.Discard)

	got := preloadTaskContext(backend, taskStartupChecks{}, log)

	if strings.Contains(got, "audit-due") {
		t.Errorf("expected no audit-due section, got %q", got)
	}
}

// Proves: preloadTaskContext logs a Warn-level message when ListClosed
// errors (e.g. a malformed bd JSON response), rather than silently skipping
// the audit-due block with no trace — and that bd list/ready sections
// are still included since only the audit-due block is affected.
func TestPreloadTaskContext_WarnsWhenListClosedErrors(t *testing.T) {
	var buf strings.Builder
	backend := &testutil.StubBackend{
		OpenList:       "ralph-abc: fix the thing",
		ReadyList:      "ralph-xyz: ready task",
		ClosedTasksErr: errBDUnavailable,
	}
	log := logging.NewWithWriter(&buf)

	got := preloadTaskContext(backend, taskStartupChecks{}, log)

	if !strings.Contains(buf.String(), "bd unavailable") {
		t.Errorf("expected Warn log to mention the ListClosed error, got log output %q", buf.String())
	}
	if strings.Contains(got, "audit-due") {
		t.Errorf("expected no audit-due section, got %q", got)
	}
	if !strings.Contains(got, "$ bd list\nralph-abc: fix the thing") || !strings.Contains(got, "$ bd ready\nralph-xyz: ready task") {
		t.Errorf("expected bd list/ready sections unaffected, got %q", got)
	}
}

// Proves: preloadTaskContext appends a "$ skipped-beads" block listing every
// open task-manager bead carrying skip_reason metadata — with reason, count,
// detail and title — so the task manager triages skips without running bd.
func TestPreloadTaskContext_AppendsSkippedBeadsBlock(t *testing.T) {
	backend := &testutil.StubBackend{
		OpenByAssignee: map[string][]tasks.OpenTaskInfo{
			config.TaskAssignee: {
				{ID: "ralph-skip", Title: "Skipped thing", Metadata: map[string]string{
					"skip_reason": "verification_rejected", "skip_detail": "AC 2 unmet", "skip_count": "3",
				}},
				{ID: "ralph-plain", Title: "Not skipped"},
			},
		},
	}

	got := preloadTaskContext(backend, taskStartupChecks{}, logging.NewWithWriter(io.Discard))

	want := "$ skipped-beads\n1 skipped beads awaiting triage:\n" +
		"ralph-skip  skip_reason=verification_rejected  skip_count=3  skip_detail=AC 2 unmet  Skipped thing"
	if !strings.Contains(got, want) {
		t.Errorf("expected skipped-beads block %q, got %q", want, got)
	}
	if strings.Contains(got, "ralph-plain") {
		t.Errorf("expected bead without skip_reason excluded, got %q", got)
	}
}

// Proves: no "$ skipped-beads" block is emitted when no task-manager bead is
// skipped, and a backend error logs a warning and omits the block.
func TestPreloadTaskContext_OmitsSkippedBeadsWhenNoneOrError(t *testing.T) {
	if got := preloadTaskContext(&testutil.StubBackend{}, taskStartupChecks{}, logging.NewWithWriter(io.Discard)); strings.Contains(got, "skipped-beads") {
		t.Errorf("expected no skipped-beads section, got %q", got)
	}

	var buf strings.Builder
	backend := &testutil.StubBackend{OpenByAssigneeErr: errBDUnavailable}
	got := preloadTaskContext(backend, taskStartupChecks{}, logging.NewWithWriter(&buf))

	if strings.Contains(got, "skipped-beads") {
		t.Errorf("expected no skipped-beads section on error, got %q", got)
	}
	if !strings.Contains(buf.String(), "bd unavailable") {
		t.Errorf("expected Warn log to mention the error, got %q", buf.String())
	}
}
