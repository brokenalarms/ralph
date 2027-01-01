package loop

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brokenalarms/ralph/internal/config"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/tasks"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// ownershipEnforcingBD puts a stateful fake bd first on PATH that applies the
// two ownership rules real bd enforces: a close is refused unless the actor
// is the bead's assignee, and an in-progress bead can only be reassigned by
// its holder. Without --actor the fake acts as "a-person", standing in for
// git's user.name. It tracks one bead, whose fields live as files in the
// returned directory; creating "refuse-close" there fails every close.
func ownershipEnforcingBD(t *testing.T) string {
	t.Helper()
	beadDir := t.TempDir()
	script := `#!/bin/sh
bead=` + beadDir + `
actor=a-person
prev=
for arg in "$@"; do
  if [ "$prev" = "--actor" ]; then actor=$arg; fi
  prev=$arg
done
holder=$(cat "$bead/assignee" 2>/dev/null)
status=$(cat "$bead/status" 2>/dev/null)
case "$1" in
  close)
    if [ -f "$bead/refuse-close" ]; then
      echo "cannot close $2: the database is locked" >&2
      exit 1
    fi
    if [ "$actor" != "$holder" ]; then
      echo "cannot close $2: assignee is \"$holder\", actor is \"$actor\"; reclaim or use --force to override" >&2
      exit 1
    fi
    echo closed > "$bead/status" ;;
  update)
    prev=
    for arg in "$@"; do
      case "$arg" in
        --assignee=*)
          wanted=${arg#--assignee=}
          if [ "$status" = in_progress ] && [ "$wanted" != "$holder" ] && [ "$actor" != "$holder" ]; then
            echo "cannot reassign $2: held by \"$holder\" (in_progress)" >&2
            exit 1
          fi
          echo "$wanted" > "$bead/assignee" ;;
        --status=*) echo "${arg#--status=}" > "$bead/status" ;;
      esac
      if [ "$prev" = "--set-metadata" ]; then echo "${arg#*=}" > "$bead/metadata-${arg%%=*}"; fi
      prev=$arg
    done ;;
  show) echo '[{"metadata":{}}]' ;;
  *) echo '[]' ;;
esac
`
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "bd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return beadDir
}

func beadField(t *testing.T, beadDir, field string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(beadDir, field))
	if err != nil {
		t.Fatalf("reading bead %s: %v", field, err)
	}
	return strings.TrimSpace(string(data))
}

func loopOverBD(t *testing.T, backend *tasks.BD) *Loop {
	t.Helper()
	dir, st := setupTestDir(t)
	cfg := Config{Dirs: workctx.WorkContext{ProjectDir: dir, WorkDir: dir}}
	logger := logging.NewWithWriter(io.Discard)
	return New(cfg, Modules{
		State:       st,
		Git:         git.NewStub(git.StubRepoConfig{ProjectDir: dir, WorkDir: dir}),
		TaskBackend: backend,
		Logger:      logger,
		Verifier:    newTestVerifier(t, cfg, logger),
	})
}

// A merged bead must end closed, or the beads that depend on it never become
// ready and the queue drains to idle. bd refuses a close from anyone but the
// bead's assignee, so the loop has to close as the assignee it claimed under.
// The same bd refusing the same close from a backend that names no actor
// proves the rule is what the loop's actor gets past.
func TestCloseOrSkip_ClosesBeadTheLoopClaimed_WhenBDRequiresActorToBeAssignee(t *testing.T) {
	beadDir := ownershipEnforcingBD(t)
	backend := &tasks.BD{ProjectDir: t.TempDir(), Actor: config.LoopAssignee}
	l := loopOverBD(t, backend)

	if err := backend.ClaimTask("ralph-merged1"); err != nil {
		t.Fatalf("ClaimTask: %v", err)
	}
	unnamed := &tasks.BD{ProjectDir: t.TempDir()}
	if err := unnamed.CloseTask("ralph-merged1", "Fixed in PR #9"); err == nil {
		t.Fatal("expected bd to refuse a close from an actor that is not the assignee")
	}

	if ok := l.closeOrSkip("ralph-merged1", "Fixed in PR #9", true); !ok {
		t.Fatal("expected the loop to close the bead it claimed")
	}
	if got := beadField(t, beadDir, "status"); got != "closed" {
		t.Errorf("bead status = %q, want closed", got)
	}
}

// When a close fails for any reason, the skip is what surfaces it to the task
// manager. That skip reassigns an in-progress bead, which bd allows only from
// its holder — so it too must run as the loop's assignee, or the bead stays in
// progress with nothing recording why.
func TestCloseOrSkip_CloseFailure_LeavesBeadOpenOnTaskManagerWithCloseFailed(t *testing.T) {
	beadDir := ownershipEnforcingBD(t)
	backend := &tasks.BD{ProjectDir: t.TempDir(), Actor: config.LoopAssignee}
	l := loopOverBD(t, backend)

	if err := backend.ClaimTask("ralph-stuck1"); err != nil {
		t.Fatalf("ClaimTask: %v", err)
	}
	if err := os.WriteFile(filepath.Join(beadDir, "refuse-close"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if ok := l.closeOrSkip("ralph-stuck1", "Fixed in PR #9", true); ok {
		t.Fatal("expected closeOrSkip to report the failed close")
	}
	if got := beadField(t, beadDir, "status"); got != "open" {
		t.Errorf("bead status = %q, want open", got)
	}
	if got := beadField(t, beadDir, "assignee"); got != config.TaskAssignee {
		t.Errorf("bead assignee = %q, want %q", got, config.TaskAssignee)
	}
	if got := beadField(t, beadDir, "metadata-"+tasks.MetaSkipReason); got != string(tasks.SkipCloseFailed) {
		t.Errorf("skip_reason = %q, want %q", got, tasks.SkipCloseFailed)
	}
}
