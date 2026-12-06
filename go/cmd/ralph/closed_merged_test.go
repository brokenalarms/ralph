package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/tasks"
	"github.com/brokenalarms/ralph/internal/testutil"
)

const closedMergedRemote = "https://github.com/owner/repo.git"

func prURLFor(n int) string {
	return "https://github.com/owner/repo/pull/" + strconv.Itoa(n)
}

func prStateStub(prs ...git.StubPR) git.Ops {
	return git.NewStub(git.StubRepoConfig{
		RemoteURL: closedMergedRemote,
		GitHub:    git.StubGitHubConfig{Available: true, PRs: prs},
	})
}

// Proves: at task-manager launch an open bead whose PR has MERGED is closed
// with the merge as evidence ("fixed in <pr-url> (merged)") and reported, so
// the session starts with the missed close already cleaned up.
func TestCloseMergedBeads_ClosesBeadWhosePRMerged(t *testing.T) {
	backend := &testutil.TrackingBackend{}
	backend.OpenWithExternalRef = []tasks.ExternalRefTask{{ID: "ralph-m", Title: "Merged", ExternalRef: prURLFor(1)}}
	prs := prStateStub(git.StubPR{Number: 1, State: git.PRStateMerged})

	got := closeMergedBeads(context.Background(), backend, prs, logging.NewWithWriter(io.Discard))

	if !reflect.DeepEqual(backend.ClosedIDs, []string{"ralph-m"}) {
		t.Fatalf("closed beads = %v, want [ralph-m]", backend.ClosedIDs)
	}
	if want := "fixed in " + prURLFor(1) + " (merged)"; backend.CloseReasons[0] != want {
		t.Errorf("close reason = %q, want %q", backend.CloseReasons[0], want)
	}
	want := closedMergedResult{Closed: []linkedBead{{ID: "ralph-m", PRNumber: 1}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("closeMergedBeads() = %+v, want %+v", got, want)
	}
}

// Proves: a bead is never closed unless its PR merged — an OPEN PR leaves it
// silently alone, a CLOSED-unmerged PR leaves it open but surfaces it for a
// decision, and an unknown state (gh unavailable, PR lookup error, or an
// external-ref that names no PR) changes nothing.
func TestCloseMergedBeads_NeverClosesUnmergedPRs(t *testing.T) {
	backend := &testutil.TrackingBackend{}
	backend.OpenWithExternalRef = []tasks.ExternalRefTask{
		{ID: "ralph-open", ExternalRef: prURLFor(2)},
		{ID: "ralph-abandoned", ExternalRef: prURLFor(3)},
		{ID: "ralph-unknown", ExternalRef: prURLFor(4)},
		{ID: "ralph-notapr", ExternalRef: "jira-123"},
	}
	prs := prStateStub(
		git.StubPR{Number: 2, State: git.PRStateOpen},
		git.StubPR{Number: 3, State: git.PRStateClosed},
	)

	got := closeMergedBeads(context.Background(), backend, prs, logging.NewWithWriter(io.Discard))

	if len(backend.ClosedIDs) != 0 {
		t.Errorf("expected no beads closed, got %v", backend.ClosedIDs)
	}
	want := closedMergedResult{ClosedUnmerged: []linkedBead{{ID: "ralph-abandoned", PRNumber: 3}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("closeMergedBeads() = %+v, want %+v", got, want)
	}
}

// Proves: when PR state cannot be read (gh unavailable → empty state, or a
// lookup error), the check closes nothing and reports nothing.
func TestCloseMergedBeads_UnknownStateClosesNothing(t *testing.T) {
	cases := map[string]git.Ops{
		"gh unavailable": git.NewStub(git.StubRepoConfig{RemoteURL: closedMergedRemote}),
		"lookup error": git.NewStub(git.StubRepoConfig{
			RemoteURL: closedMergedRemote,
			GitHub:    git.StubGitHubConfig{Available: true, GetPRErr: errors.New("gh down"), PRs: []git.StubPR{{Number: 1, State: git.PRStateMerged}}},
		}),
	}
	for name, prs := range cases {
		t.Run(name, func(t *testing.T) {
			backend := &testutil.TrackingBackend{}
			backend.OpenWithExternalRef = []tasks.ExternalRefTask{{ID: "ralph-m", ExternalRef: prURLFor(1)}}

			got := closeMergedBeads(context.Background(), backend, prs, logging.NewWithWriter(io.Discard))

			if len(backend.ClosedIDs) != 0 {
				t.Errorf("expected no beads closed, got %v", backend.ClosedIDs)
			}
			if !reflect.DeepEqual(got, closedMergedResult{}) {
				t.Errorf("closeMergedBeads() = %+v, want empty", got)
			}
		})
	}
}

// Proves: the "$ closed-merged" block lists closures and closed-unmerged
// beads on their own lines, omitting an empty line, and is absent entirely
// when there is nothing to report so the task manager stays silent.
func TestFormatClosedMerged(t *testing.T) {
	both := closedMergedResult{
		Closed:         []linkedBead{{ID: "ralph-a", PRNumber: 1}, {ID: "ralph-b", PRNumber: 2}},
		ClosedUnmerged: []linkedBead{{ID: "ralph-c", PRNumber: 3}},
	}
	want := "$ closed-merged\nclosed (PR merged): ralph-a (PR #1) ralph-b (PR #2)\n" +
		"PR closed without merge — needs a decision: ralph-c (PR #3)"
	if got := formatClosedMerged(both); got != want {
		t.Errorf("formatClosedMerged(both) = %q, want %q", got, want)
	}

	onlyUnmerged := closedMergedResult{ClosedUnmerged: []linkedBead{{ID: "ralph-c", PRNumber: 3}}}
	if got := formatClosedMerged(onlyUnmerged); strings.Contains(got, "PR merged") {
		t.Errorf("expected no closed line, got %q", got)
	}

	if got := formatClosedMerged(closedMergedResult{}); got != "" {
		t.Errorf("formatClosedMerged(empty) = %q, want empty", got)
	}
}

// Proves: the merged-bead close runs before the open/ready lists are read,
// so the "$ bd list" block in the same startup context no longer shows a bead
// the check just closed — exercised through the real bd backend against a
// stateful fake bd binary.
func TestTaskStartupContext_ClosesBeforeListingOpenBeads(t *testing.T) {
	bin := t.TempDir()
	closedMarker := filepath.Join(bin, "closed")
	script := `#!/bin/sh
case "$*" in
  "list --status=open --json --limit=0")
    if [ -f ` + closedMarker + ` ]; then echo '[]'; else echo '[{"id":"ralph-merged","title":"Merged","external_ref":"` + prURLFor(5) + `"}]'; fi ;;
  "close ralph-merged"*) touch ` + closedMarker + ` ;;
  "list")
    if [ -f ` + closedMarker + ` ]; then echo 'ralph-other'; else echo 'ralph-merged ralph-other'; fi ;;
  "ready") echo 'ralph-other' ;;
  *) echo '[]' ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "bd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	backend := &tasks.BD{ProjectDir: t.TempDir()}
	prs := prStateStub(git.StubPR{Number: 5, State: git.PRStateMerged})

	got := taskStartupContext(context.Background(), taskStartupInput{
		Backend:    backend,
		PRs:        prs,
		ProjectDir: t.TempDir(),
		Log:        logging.NewWithWriter(io.Discard),
	})

	if !strings.Contains(got, "$ bd list\nralph-other") {
		t.Errorf("expected bd list block without the closed bead, got %q", got)
	}
	if !strings.Contains(got, "$ closed-merged\nclosed (PR merged): ralph-merged (PR #5)") {
		t.Errorf("expected closed-merged block reporting ralph-merged, got %q", got)
	}
}

// Proves: ralph task's startup context tells the task manager when the
// project has no test command — so it can make "set up the test suite" the
// first bead — and says nothing once a ralph:verify npm script exists.
func TestTaskStartupContext_ReportsMissingVerifyCommand(t *testing.T) {
	const block = "$ verify-command\nnone found"
	log := logging.NewWithWriter(io.Discard)

	bare := t.TempDir()
	got := taskStartupContext(context.Background(), taskStartupInput{Backend: &testutil.StubBackend{}, PRs: prStateStub(), ProjectDir: bare, Log: log})
	if !strings.Contains(got, block) {
		t.Errorf("expected verify-command block for project without a test command, got %q", got)
	}

	withScript := t.TempDir()
	pkg := `{"scripts":{"ralph:verify":"node --test"}}`
	if err := os.WriteFile(filepath.Join(withScript, "package.json"), []byte(pkg), 0o644); err != nil {
		t.Fatal(err)
	}
	got = taskStartupContext(context.Background(), taskStartupInput{Backend: &testutil.StubBackend{}, PRs: prStateStub(), ProjectDir: withScript, Log: log})
	if strings.Contains(got, "$ verify-command") {
		t.Errorf("expected no verify-command block when ralph:verify exists, got %q", got)
	}
}
