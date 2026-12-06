package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/tasks"
	"github.com/brokenalarms/ralph/internal/verify"
)

// prStateSource reads a PR's state through the git module, the only place
// ralph talks to GitHub.
type prStateSource interface {
	GetPRState(ctx context.Context, prNumber int) (git.PRState, error)
}

// linkedBead is an open bead together with the PR its external-ref names.
type linkedBead struct {
	ID       string
	PRNumber int
}

// closedMergedResult is the outcome of the launch-time merged-but-open check:
// beads closed because their PR merged, and beads left open because their PR
// was closed without merging.
type closedMergedResult struct {
	Closed         []linkedBead
	ClosedUnmerged []linkedBead
}

// closeMergedBeads closes every open bead whose external-ref PR has merged.
// A bead is never closed on any other evidence: an open PR, an unknown state
// (gh unavailable or a lookup error), or a ref naming no PR leaves it alone,
// and a PR closed without merging is reported for the user to decide.
func closeMergedBeads(ctx context.Context, backend tasks.Backend, prs prStateSource, log *logging.Logger) closedMergedResult {
	var result closedMergedResult
	linked, err := backend.ListOpenWithExternalRef()
	if err != nil {
		log.Emit(logging.Opts{Level: logging.Warn}, "bd list open with external-ref failed, skipping merged-bead close: %v", err)
		return result
	}
	for _, task := range linked {
		prNumber := git.PRNumberFromRef(task.ExternalRef)
		if prNumber == 0 {
			continue
		}
		state, stateErr := prs.GetPRState(ctx, prNumber)
		if stateErr != nil {
			log.Emit(logging.Opts{Level: logging.Warn}, "PR #%d state lookup for %s failed: %v", prNumber, task.ID, stateErr)
			continue
		}
		bead := linkedBead{ID: task.ID, PRNumber: prNumber}
		switch state {
		case git.PRStateMerged:
			if closeErr := backend.CloseTask(task.ID, "fixed in "+task.ExternalRef+" (merged)"); closeErr != nil {
				log.Emit(logging.Opts{Level: logging.Warn}, "closing merged bead %s failed: %v", task.ID, closeErr)
				continue
			}
			result.Closed = append(result.Closed, bead)
		case git.PRStateClosed:
			result.ClosedUnmerged = append(result.ClosedUnmerged, bead)
		}
	}
	return result
}

// taskStartupChecks carries the launch-time checks whose outcomes the
// startup context reports alongside the preloaded bd lists.
type taskStartupChecks struct {
	closedMerged       closedMergedResult
	testCommandMissing bool
}

type taskStartupInput struct {
	Backend      tasks.Backend
	PRs          prStateSource
	ConfigVerify string
	ProjectDir   string
	Log          *logging.Logger
}

// taskStartupContext closes merged-but-open beads first, so the open and
// ready lists preloaded afterwards already reflect those closures.
func taskStartupContext(ctx context.Context, in taskStartupInput) string {
	checks := taskStartupChecks{
		closedMerged:       closeMergedBeads(ctx, in.Backend, in.PRs, in.Log),
		testCommandMissing: verify.DetectTestCommand(in.ConfigVerify, in.ProjectDir) == nil,
	}
	return preloadTaskContext(in.Backend, checks, in.Log)
}

// formatVerifyCommand renders the "$ verify-command" startup context block
// the task-manager prompt reads as the signal to create the test-suite setup
// bead, returning "" when the project has a test command.
func formatVerifyCommand(testCommandMissing bool) string {
	if !testCommandMissing {
		return ""
	}
	return "$ verify-command\nnone found"
}

// formatClosedMerged renders the merged-but-open check's outcome as the
// "$ closed-merged" startup context block the task-manager prompt echoes,
// returning "" when there is nothing to report.
func formatClosedMerged(r closedMergedResult) string {
	var lines []string
	if len(r.Closed) > 0 {
		lines = append(lines, "closed (PR merged): "+formatLinkedBeads(r.Closed))
	}
	if len(r.ClosedUnmerged) > 0 {
		lines = append(lines, "PR closed without merge — needs a decision: "+formatLinkedBeads(r.ClosedUnmerged))
	}
	if len(lines) == 0 {
		return ""
	}
	return "$ closed-merged\n" + strings.Join(lines, "\n")
}

func formatLinkedBeads(beads []linkedBead) string {
	parts := make([]string, len(beads))
	for i, b := range beads {
		parts[i] = fmt.Sprintf("%s (PR #%d)", b.ID, b.PRNumber)
	}
	return strings.Join(parts, " ")
}
