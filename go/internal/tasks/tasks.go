// Package tasks defines the task backend interface and the bd implementation.
package tasks

import (
	"strconv"
	"time"
)

// TaskInfo holds the result of a GetNextTaskInfo call.
// FollowUp is a problem the verifier noticed while reviewing SourceID that
// the change did not cause and should not fix.
type FollowUp struct {
	SourceID string
	Title    string
	Detail   string
}

type TaskInfo struct {
	ID       string
	Title    string
	Priority *int
	Assignee string // populated by list queries; empty when not requested
}

// ClosedTaskInfo holds a closed bead's audit-relevant fields.
type ClosedTaskInfo struct {
	ID       string
	Title    string
	Assignee string
	ClosedAt time.Time
	Metadata map[string]string
}

// OpenTaskInfo holds an open bead's identity and metadata.
type OpenTaskInfo struct {
	ID       string
	Title    string
	Metadata map[string]string
}

// ExternalRefTask is an open bead linked to an external reference (a PR URL).
type ExternalRefTask struct {
	ID          string
	Title       string
	ExternalRef string
}

// ExternalRefInfo is a bead of any status linked to an external reference,
// with the assignee that owns the linked work.
type ExternalRefInfo struct {
	ID          string
	Assignee    string
	ExternalRef string
}

// SkippedTaskInfo is an open bead the loop skipped, awaiting triage.
type SkippedTaskInfo struct {
	ID     string
	Title  string
	Reason SkipReason
	Detail string
	Count  int
}

// Compactor is implemented by backends whose storage accumulates history that
// needs periodic collapsing. It is deliberately separate from Backend: a
// backend that needs no maintenance simply does not implement it, and callers
// type-assert rather than every implementation growing a no-op method.
type Compactor interface {
	// Compact collapses stored history older than days. Implementations may
	// rewrite storage, so callers must only call this while idle.
	Compact(days int) error
}

// Backend abstracts task tracking so ralph can drive iteration.
type Backend interface {
	// Init prepares the backend for use (e.g. health checks).
	Init() error

	// HasRemaining reports whether uncompleted tasks exist.
	HasRemaining() (bool, error)

	// CountCompleted returns the number of finished tasks.
	CountCompleted() (int, error)

	// CountRemaining returns the number of unfinished tasks.
	CountRemaining() (int, error)

	// CountTotal returns the number of actionable tasks (remaining + completed),
	// excluding skipped or otherwise non-actionable items.
	CountTotal() (int, error)

	// GetNextTask returns the description of the next task to work on.
	// Returns empty string when no tasks remain.
	GetNextTask() (string, error)

	// GetNextTaskID returns the identifier for the next task.
	// Returns empty string when no tasks remain.
	GetNextTaskID() (string, error)

	// GetNextTaskInfo returns the ID, description, and priority of the next task
	// in a single backend query, avoiding the race condition where separate
	// GetNextTask/GetNextTaskID calls could return data from different tasks.
	GetNextTaskInfo() (TaskInfo, error)

	// HasTasks reports whether any tasks exist at all.
	HasTasks() (bool, error)

	// CloseTask marks a task as complete.
	CloseTask(id string, reason string) error

	// FileFollowUp records a problem the verifier noticed outside the change
	// it reviewed as a new bead for the task manager to triage.
	FileFollowUp(f FollowUp) error

	// SkipTask reassigns the bead to config.TaskAssignee with status=open,
	// removing it from the loop's bd ready --assignee=ralph-loop inbox.
	// Assignee alone carries current skip state — no label is set. reason
	// categorizes why the task was skipped; detail carries any free-form
	// specifics (a branch name, blocker IDs, ...) kept separate from the
	// category rather than concatenated into it. Both are recorded as a bead
	// comment, and also stamped as skip_reason/skip_detail metadata alongside
	// skipped_at (unix timestamp of this skip) and skip_count (incremented on
	// every skip) — metadata records only the latest event plus the count;
	// comments are the full skip history. Un-skip by reassigning back to
	// ralph-loop via bd update <id> --assignee=ralph-loop; no label or
	// metadata cleanup is needed.
	SkipTask(id string, reason SkipReason, detail string) error

	// SetResumeTaskID tells the backend to check this task first before
	// falling through to the ready queue. If the task is still
	// open/in_progress, it is returned by GetNextTaskInfo.
	SetResumeTaskID(id string)

	// ClaimTask sets a task to status=in_progress via the canonical beads
	// claim mechanism (bd update <id> --claim), removing it from bd ready
	// so no other actor can select it concurrently.
	ClaimTask(id string) error

	// ReopenTask sets an in-progress task back to open status so it
	// returns to the ready queue.
	ReopenTask(id string) error

	// ExecutionInstructions returns the prompt text for the execution phase.
	ExecutionInstructions() (string, error)

	// SetState sets an operational state dimension on a task (e.g. phase=implementing).
	SetState(id, dimension, value, reason string) error

	// GetState returns the current value of a state dimension on a task.
	GetState(id, dimension string) (string, error)

	// GetDescription returns the description/body of a task by ID.
	GetDescription(id string) (string, error)

	// GetAcceptance returns the acceptance criteria for a task by ID.
	GetAcceptance(id string) (string, error)

	// GetFullContext returns the complete human-readable task context
	// (title, description, notes, labels, dependencies, comments).
	GetFullContext(id string) (string, error)

	// ProjectContext returns pre-assembled context about the project's task
	// state for prompt injection (config, open beads, recently closed beads).
	ProjectContext() (string, error)

	// GetExternalRef returns the external reference (e.g. "gh-123") for a task.
	GetExternalRef(id string) (string, error)

	// SetExternalRef sets the external reference on a task (e.g. "gh-123" for PR #123).
	SetExternalRef(id, ref string) error

	// AppendNotes appends a message to the task's notes field.
	AppendNotes(id, msg string) error

	// ListOpen returns the raw output of `bd list` (open, non-closed issues)
	// as human-readable text, for startup prompt preload.
	ListOpen() (string, error)

	// ListReady returns the raw output of `bd ready` (issues unblocked and
	// ready to work on) as human-readable text, for startup prompt preload.
	ListReady() (string, error)

	// ListClosed returns ClosedTaskInfo for every closed issue, across all
	// assignees, with no result-count truncation (unlike bd list's default
	// 50-result cap). Callers filter by assignee/window/metadata themselves —
	// this is the deterministic input to the recent-closure audit window.
	ListClosed() ([]ClosedTaskInfo, error)

	// ListOpenByAssignee returns OpenTaskInfo for every open issue assigned
	// to assignee, with metadata — the input to the skipped-bead triage list.
	ListOpenByAssignee(assignee string) ([]OpenTaskInfo, error)

	// ListOpenWithExternalRef returns every status=open issue (never
	// in_progress) that carries an external reference — the input to the
	// merged-but-open close check.
	ListOpenWithExternalRef() ([]ExternalRefTask, error)

	// ListExternalRefs returns every issue of any status that carries an
	// external reference, with its assignee — the input to PR ownership
	// checks, where the owning bead is often already closed.
	ListExternalRefs() ([]ExternalRefInfo, error)

	// SetMetadata sets a custom metadata key-value pair on a task.
	SetMetadata(id, key, value string) error

	// GetMetadata returns the value of a custom metadata key on a task.
	GetMetadata(id, key string) (string, error)

	// GetOpenDependents returns the IDs of open issues that depend on the given task.
	// Returns nil when there are no open dependents or when the query fails.
	GetOpenDependents(id string) ([]string, error)

	// ListInProgressByAssignee returns TaskInfo for all in_progress tasks assigned
	// to the given assignee. Used to detect stuck-loop conditions where no tasks are
	// ready because they are all blocked by an in_progress task the loop owns.
	ListInProgressByAssignee(assignee string) ([]TaskInfo, error)

	// ListAllInProgress returns TaskInfo (with Assignee populated) for all
	// in_progress tasks across all assignees. Used to detect stall conditions
	// where a non-loop actor holds an in_progress task that blocks ready work.
	ListAllInProgress() ([]TaskInfo, error)

	// IsReady reports whether a task is ready to work on: its dependencies array
	// is empty OR every entry has status=closed. Returns false (no error) for any
	// non-closed dep. Use immediately before agent invocation to detect dep-graph
	// mutations that occurred between selection and start.
	IsReady(id string) (bool, error)

	// Label returns a human-readable name for the backend.
	Label() string
}

// AuditWindow is the recent-closure audit lookback: how far back from now a
// closed bead is still eligible to appear in the audit-window prompt block.
const AuditWindow = 72 * time.Hour

// Audit metadata keys. AuditedKey records when an audit actually ran on a
// bead; AuditSkippedKey records when the user chose to skip it, so the two
// stay distinguishable afterwards.
const (
	AuditedKey      = "audited"
	AuditSkippedKey = "audit_skipped"
)

// auditHandled reports whether a bead was audited or its audit was skipped.
func auditHandled(c ClosedTaskInfo) bool {
	_, audited := c.Metadata[AuditedKey]
	_, skipped := c.Metadata[AuditSkippedKey]
	return audited || skipped
}

// UnauditedClosures filters closed to the beads the recent-closure audit
// should surface: assigned to assignee, closed within window of now, and
// neither audited nor skipped. closed is expected to be the
// complete, untruncated closed-bead set (see ListClosed) — this function
// applies no result-count limit of its own.
//
// The audit floor is derived from the data, not any file: among the
// assignee+window-matching beads that were audited or skipped, the
// minimum ClosedAt is the floor. Unstamped beads closed before that floor
// predate the audited scheme's cutover and are treated as already handled.
// With no stamped bead in the window there is no floor and every unstamped
// in-window closure surfaces, unchanged from prior behavior.
func UnauditedClosures(closed []ClosedTaskInfo, assignee string, now time.Time, window time.Duration) []ClosedTaskInfo {
	cutoff := now.Add(-window)

	var inWindow []ClosedTaskInfo
	for _, c := range closed {
		if c.Assignee != assignee {
			continue
		}
		if c.ClosedAt.Before(cutoff) {
			continue
		}
		inWindow = append(inWindow, c)
	}

	var floor time.Time
	for _, c := range inWindow {
		if !auditHandled(c) {
			continue
		}
		if floor.IsZero() || c.ClosedAt.Before(floor) {
			floor = c.ClosedAt
		}
	}

	var result []ClosedTaskInfo
	for _, c := range inWindow {
		if auditHandled(c) {
			continue
		}
		if !floor.IsZero() && c.ClosedAt.Before(floor) {
			continue
		}
		result = append(result, c)
	}
	return result
}

// SkippedTasks selects the open beads carrying a non-empty skip_reason, the
// set the task manager triages at startup. A missing or unparseable
// skip_count reads as 0.
func SkippedTasks(open []OpenTaskInfo) []SkippedTaskInfo {
	var skipped []SkippedTaskInfo
	for _, t := range open {
		reason := t.Metadata[MetaSkipReason]
		if reason == "" {
			continue
		}
		count, _ := strconv.Atoi(t.Metadata[MetaSkipCount])
		skipped = append(skipped, SkippedTaskInfo{
			ID:     t.ID,
			Title:  t.Title,
			Reason: SkipReason(reason),
			Detail: t.Metadata[MetaSkipDetail],
			Count:  count,
		})
	}
	return skipped
}
