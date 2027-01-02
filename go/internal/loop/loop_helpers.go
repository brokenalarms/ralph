package loop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/brokenalarms/ralph/internal/analyzer"
	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/tasks"
)

// binaryHashChanged returns true when the on-disk binary at os.Executable()
// has a different SHA-256 than the hash captured at loop startup. Returns
// false when the startup hash is unset (hash guard disabled) or on error.
func (l *Loop) binaryHashChanged() bool {
	if len(l.startupBinaryHash) == 0 {
		return false
	}
	current, err := l.binaryHasher.Hash()
	if err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Loop, Level: logging.Warn}, "Evolve: binary hash check failed: %v — skipping restart", err)
		return false
	}
	return !bytes.Equal(l.startupBinaryHash, current)
}

// teardownWorktree removes the loop's worktree after a task is complete and
// its work is on the remote. The git module's RemoveWorktree clears the on-disk
// worktree, deletes the local branch, and empties the worktree state markers so
// the next startup does not attempt to resume a gone directory.
func (l *Loop) teardownWorktree() {
	l.taskEnded = false
	l.git.RemoveWorktree()
	if err := l.state.ClearCurrentTask(); err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "ClearCurrentTask after teardown: %v", err)
	}
}

// recycleOrTeardownWorktree disposes of a shipped task's worktree. When the
// git module can reuse it in place (keep_build_dirs is set) the next task
// starts in the same directory with its build folders intact; otherwise the
// worktree is removed and the next task sets up a new one.
func (l *Loop) recycleOrTeardownWorktree(ctx context.Context, st *loopState) {
	if !l.git.RecycleWorktree(ctx) {
		l.teardownWorktree()
		st.worktreeNeedsSetup = true
		return
	}
	l.taskEnded = false
	l.worktreeIdle = true
	if err := l.state.ClearCurrentTask(); err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "ClearCurrentTask after worktree reuse: %v", err)
	}
}

// finishEndedTask tears down the worktree of a task that has ended. It runs
// before every task selection and on loop exit, so whichever way a task ends,
// its worktree never outlives it.
func (l *Loop) finishEndedTask(st *loopState) {
	if !l.taskEnded {
		return
	}
	l.teardownWorktree()
	st.worktreeNeedsSetup = true
	l.state.WriteRunBranch("")
}

// postTaskAndMaybeEvolve runs the post-task hook unconditionally, then checks
// whether the binary changed (when cfg.Evolve is true). Returns signalEvolve
// if the binary hash changed, signalSkipped otherwise. Called from exactly two
// places in iterLoop: end-of-task (after completeTask) and end-of-wait (after
// waitForTasks). Must not be called on signalRetry or when ctx is cancelled.
func (l *Loop) postTaskAndMaybeEvolve(ctx context.Context, taskID string, prNumber int, merged bool) postSignalAction {
	l.execRunPostTask(ctx, taskID, prNumber, merged)
	if l.cfg.Evolve {
		return l.maybeEvolve(signalSkipped)
	}
	return signalSkipped
}

// maybeEvolve checks whether the on-disk binary has changed since loop
// startup. If it has, it records the evolve_restart status and returns
// signalEvolve so the caller can restart. When the binary is unchanged,
// it logs the decision and returns fallback so the iteration continues
// normally. Must be called only after execRunPostTask has returned.
func (l *Loop) maybeEvolve(fallback postSignalAction) postSignalAction {
	if l.binaryHashChanged() {
		l.logger.Phase("Evolve: binary changed — restarting")
		l.state.Write("status", "evolve_restart") //nolint:errcheck
		return signalEvolve
	}
	l.logger.Emit(logging.Opts{Domain: logging.Loop}, "Evolve: binary unchanged — continuing")
	return fallback
}

// initialize performs all one-time setup: state config write and worktree sync.
// The caller is responsible for calling limiter.Init() before initialize.
func (l *Loop) initialize(ctx context.Context) error {
	l.state.ClearCompletedTasksFile()

	return l.initWorktree(ctx)
}

// reconcileOrphanedClaims reopens loop-owned in_progress beads stranded by a
// prior session that crashed, was killed, or abandoned an iteration without
// releasing the claim. Runs exactly once at startup, before the iteration loop.
//
// The genuine resume target (current_task_id) is excluded so a real mid-task
// resume still resumes its in_progress bead. Every other ralph-loop/in_progress
// bead is a stale orphan: it is invisible to `bd ready` (which excludes
// in_progress) and, when it has no open dependents, is never recovered by
// detectStuckInProgress — so without this it stays stranded permanently.
// Reopening (status=open, assignee=ralph-loop preserved) returns it to the
// loop's `bd ready` inbox to be re-selected by priority.
func (l *Loop) reconcileOrphanedClaims() {
	resumeID, _ := l.state.Read("current_task_id")
	orphans, err := tasks.OrphanedLoopClaims(l.taskBackend, resumeID)
	if err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Beads, Level: logging.Warn}, "Orphan reconcile: failed to list in_progress claims: %v", err)
		return
	}
	for _, id := range orphans {
		if reopenErr := l.taskBackend.ReopenTask(id); reopenErr != nil {
			l.logger.Emit(logging.Opts{Domain: logging.Beads, Level: logging.Warn}, "Orphan reconcile: failed to reopen %s: %v", id, reopenErr)
			continue
		}
		l.logger.Emit(logging.Opts{Domain: logging.Beads}, "Reopened orphaned loop claim %s left in_progress by a prior session", id)
	}
}

// initWorktree restores worktree state on resume and syncs to the correct base.
// Derives the stack head from completed beads, then rebases onto it
// (or the default branch if no stack exists).
func (l *Loop) initWorktree(ctx context.Context) error {
	if l.git.GetWorktreeBranch() == "" || l.git.GetWorkDir() == l.git.GetProjectDir() {
		return nil
	}

	// One-time sync: rebase onto latest base so the first iteration
	// starts from a clean state. BranchForTask handles this on subsequent
	// iterations, but we need it here before the loop starts.
	completedBranches := l.completedBranches()
	if err := l.git.SyncWorktreeBase(ctx, completedBranches); err != nil {
		if ctx.Err() != nil {
			l.state.Write("status", "stopped")
			return nil
		}
		// A local-rebase abort on an in-flight branch is recoverable: the
		// branch state is intact, the agent or the next task boundary will
		// handle divergence. Warn and continue rather than stranding the loop.
		var localConflict *git.LocalRebaseConflictError
		var transportErr *git.TransportError
		switch {
		case errors.As(err, &localConflict):
			l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "%v — continuing with stale base", localConflict)
		case errors.As(err, &transportErr):
			// A transient transport failure at startup is recoverable: the worktree
			// is still intact, and BranchForTask will retry the fetch per-task.
			l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "Startup sync fetch failed (transient) — continuing: %v", err)
		default:
			l.state.Write("status", "error")
			return fmt.Errorf("initial rebase failed: %w", err)
		}
	}

	// If resuming the same task, mark the branch as already renamed so
	// BranchForTask doesn't re-rename it on the first iteration.
	if lastID, _ := l.state.Read("current_task_id"); lastID != "" {
		l.taskBackend.SetResumeTaskID(lastID)
	}
	nextInfo, _ := l.taskBackend.GetNextTaskInfo()
	lastID, _ := l.state.Read("current_task_id")
	lastTask, _ := l.state.Read("last_task")
	if !isNewTask(lastID, lastTask, nextInfo.ID, nextInfo.Title) {
		l.git.SetBranchRenamed(true)
	}

	worktreeBranch := l.git.GetWorktreeBranch()
	if worktreeBranch != git.WipBranchName() {
		l.logger.Emit(logging.Opts{Domain: logging.Git}, "Worktree on previous-session branch %s — will reset for next task", worktreeBranch)
	} else {
		l.logger.Emit(logging.Opts{Domain: logging.Git}, "Branch: %s", worktreeBranch)
	}
	l.state.WriteRunBranch(worktreeBranch)
	return nil
}

type analyzeIterationParams struct {
	hasDiff      bool
	changedFiles []string
	completed    bool
}

// analyzeIteration assembles an IterationState from pre-computed git data and
// log content. The caller is responsible for calling analyzer.Analyze on the
// returned state.
func analyzeIteration(p analyzeIterationParams, rawLogPath string, logStart int, headBefore, headAfter, taskKey string) analyzer.IterationState {
	iterLog := readLogFrom(rawLogPath, logStart)
	newCommits := headBefore != "" && headAfter != "" && headBefore != headAfter

	return analyzer.IterationState{
		HasDiff:      p.hasDiff,
		NewCommits:   newCommits,
		HasSignal:    p.completed,
		ChangedFiles: p.changedFiles,
		IterationLog: iterLog,
		TaskKey:      taskKey,
	}
}

// processRunOutcome logs the Claude result and records attempts. Returns the
// diffStat (needed by signal handling) and halt=true if the analyzer says to
// stop (caller should return nil).
func (l *Loop) processRunOutcome(result claude.Result, elapsed time.Duration, runIteration int, prep iterationPrompt, taskID, nextTask string, analysisResult analyzer.Result, headAfter string) (string, bool, analyzer.Action) {
	if result.Summary != "" {
		l.logger.Emit(logging.Opts{Domain: logging.LLM, Model: l.cfg.WorkingModel}, "Summary: %s", result.Summary)
	}

	iterationEnd := "complete"
	if result.Interrupted {
		iterationEnd = "interrupted"
	}
	l.logger.Emit(logging.Opts{}, "Run iteration %d %s (%dm%ds).",
		runIteration, iterationEnd, int(elapsed.Minutes()), int(elapsed.Seconds())%60)

	diffStat := l.git.DiffStatRange(prep.headBefore, headAfter)

	summary := result.Summary
	if summary == "" {
		summary = "no completion summary"
	}
	analysisDesc := analysisResult.Reason
	if analysisDesc == "" {
		analysisDesc = "continue"
	}

	switch analysisResult.Action {
	case analyzer.Halt:
		l.logger.Emit(logging.Opts{Domain: logging.Analyzer, Level: logging.Error}, "Halting: %s", analysisResult.Reason)
		if analysisResult.Detail != "" {
			l.logger.Emit(logging.Opts{Domain: logging.Analyzer, Level: logging.Error}, "  %s", analysisResult.Detail)
		}
		l.recordAttempt(AttemptEvent{Summary: "Halted: " + analysisResult.Reason, DiffStat: diffStat, Analysis: analysisResult.Detail})
		l.state.Write("status", "halted_"+analysisResult.Reason)
		l.git.TagTaskEnd(taskID)
		return diffStat, true, analysisResult.Action
	case analyzer.Skip:
		skipReason := tasks.SkipAnalyzer
		if analysisResult.Reason == string(tasks.SkipStagnation) {
			skipReason = tasks.SkipStagnation
		}
		if l.appWideRecurrence(skipReason) {
			l.haltAppWide(taskID, skipReason, analysisResult.Reason)
			l.recordAttempt(AttemptEvent{Summary: "Halted: app_wide:" + string(skipReason), DiffStat: diffStat, Analysis: analysisResult.Reason})
			return diffStat, true, analysisResult.Action
		}
		l.skipTask(taskID, skipReason, analysisResult.Reason)
		l.recordSkipStreak(skipReason)
		l.logger.Emit(logging.Opts{Domain: logging.Analyzer, Level: logging.Warn}, "Skipping task %s: %s", taskID, analysisResult.Reason)
		l.recordAttempt(AttemptEvent{Summary: "Skipped: " + analysisResult.Reason, DiffStat: diffStat, Analysis: analysisResult.Reason})
		l.state.Write("status", "skipped_analyzer_"+analysisResult.Reason)
		l.git.TagTaskEnd(taskID)
		return diffStat, false, analysisResult.Action
	case analyzer.Warn:
		l.logger.Emit(logging.Opts{Domain: logging.Analyzer, Level: logging.Warn}, "Analysis: %s", analysisResult.Reason)
		l.recordAttempt(AttemptEvent{Summary: summary, DiffStat: diffStat, Analysis: "warn: " + analysisDesc})
	default:
		if !result.Completed {
			l.recordAttempt(AttemptEvent{Summary: summary, DiffStat: diffStat, Analysis: analysisDesc})
		}
	}

	return diffStat, false, analysisResult.Action
}
