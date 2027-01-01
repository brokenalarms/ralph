package tasks

import (
	"context"
	"slices"
	"testing"

	"github.com/brokenalarms/ralph/internal/config"
)

// recordedBD returns a BD acting as actor, and the bd invocations it makes.
func recordedBD(t *testing.T, actor string) (*BD, *[][]string) {
	t.Helper()
	var calls [][]string
	b := setupBD(t, func(_ context.Context, _ string, args ...string) (string, error) {
		calls = append(calls, args)
		if args[0] == "show" {
			return `[{"metadata":{}}]`, nil
		}
		return "[]", nil
	})
	b.Actor = actor
	return b, &calls
}

func namesActor(args []string, actor string) bool {
	i := slices.Index(args, "--actor")
	return i >= 0 && i+1 < len(args) && args[i+1] == actor
}

func isBeadWrite(args []string) bool {
	switch args[0] {
	case "close", "update", "set-state":
		return true
	case "comments":
		return len(args) > 1 && args[1] == "add"
	}
	return false
}

// bd takes the actor from git's user.name unless told otherwise, and refuses
// a close or an in-progress reassignment from anyone but the bead's assignee.
// Every write the loop makes therefore has to name the loop's assignee, or a
// merged bead stays in progress and the skip that would report it fails too.
func TestBD_EveryBeadWriteNamesTheConfiguredActor(t *testing.T) {
	writes := map[string]func(b *BD) error{
		"close":        func(b *BD) error { return b.CloseTask("ralph-a1", "done") },
		"skip":         func(b *BD) error { return b.SkipTask("ralph-a1", SkipCloseFailed, "detail") },
		"claim":        func(b *BD) error { return b.ClaimTask("ralph-a1") },
		"reopen":       func(b *BD) error { return b.ReopenTask("ralph-a1") },
		"set state":    func(b *BD) error { return b.SetState("ralph-a1", "phase", "implementing", "") },
		"set metadata": func(b *BD) error { return b.SetMetadata("ralph-a1", "k", "v") },
		"external ref": func(b *BD) error { return b.SetExternalRef("ralph-a1", "https://example.com/pull/1") },
		"append notes": func(b *BD) error { return b.AppendNotes("ralph-a1", "note") },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			b, calls := recordedBD(t, config.LoopAssignee)
			if err := write(b); err != nil {
				t.Fatal(err)
			}
			seen := 0
			for _, args := range *calls {
				if !isBeadWrite(args) {
					continue
				}
				seen++
				if !namesActor(args, config.LoopAssignee) {
					t.Errorf("bd %v does not name actor %s", args, config.LoopAssignee)
				}
			}
			if seen == 0 {
				t.Fatalf("expected at least one bead write, got calls %v", *calls)
			}
		})
	}
}

// `ralph feedback` and the server append a person's note through a backend
// with no assignee of its own; those writes stay attributed to that person.
func TestBD_NoActorConfigured_LeavesActorToBD(t *testing.T) {
	b, calls := recordedBD(t, "")
	if err := b.AppendNotes("ralph-a1", "note"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected one bd call, got %v", *calls)
	}
	if slices.Contains((*calls)[0], "--actor") {
		t.Errorf("expected no --actor, got %v", (*calls)[0])
	}
}
