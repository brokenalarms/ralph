package tasks

import (
	"reflect"
	"testing"
)

// Proves the SkipReason typed enum exists with one stable string constant
// per skip category (ralph-6qg6 AC 1 & 2), so future consumers (bead
// metadata persistence, loop-control cascade logic) have a single typed
// source of truth instead of scattered string literals.
func TestSkipReason_ConstantsAreStableStrings(t *testing.T) {
	cases := []struct {
		reason SkipReason
		want   string
	}{
		{SkipCompaction, "compaction_detected"},
		{SkipIdleTimeout, "idle_timeout_max_failures"},
		{SkipFailedStart, "failed_start_limit_reached"},
		{SkipVerificationRejected, "verification_rejected"},
		{SkipCloseFailed, "close_failed"},
		{SkipDependencyBlocked, "dependency_blocked_by"},
		{SkipPushFailed, "push_failed"},
		{SkipPRCreationFailed, "pr_creation_failed"},
		{SkipNoNetChange, "no_net_change"},
		{SkipTransportError, "transport_error"},
		{SkipAnalyzer, "analyzer"},
		{SkipAlreadyCompleted, "already_completed_this_session"},
		{SkipWouldStrandDependents, "would_strand_dependents"},
		{SkipStagnation, "stagnation"},
	}

	seen := make(map[SkipReason]bool, len(cases))
	for _, c := range cases {
		if string(c.reason) != c.want {
			t.Errorf("%v: got %q, want %q", c.reason, string(c.reason), c.want)
		}
		if seen[c.reason] {
			t.Errorf("duplicate SkipReason value %q", c.reason)
		}
		seen[c.reason] = true
	}
}

// Proves: the skipped-bead triage list keeps only open beads that carry a
// non-empty skip_reason, so un-skipped or never-skipped task-manager beads
// do not appear in the startup triage block.
func TestSkippedTasks_KeepsOnlyBeadsWithSkipReason(t *testing.T) {
	open := []OpenTaskInfo{
		{ID: "ralph-skip", Title: "Skipped one", Metadata: map[string]string{
			"skip_reason": string(SkipVerificationRejected), "skip_detail": "AC 2 unmet", "skip_count": "3",
		}},
		{ID: "ralph-plain", Title: "Never skipped", Metadata: map[string]string{"branch": "x"}},
		{ID: "ralph-cleared", Title: "Un-skipped", Metadata: map[string]string{"skip_reason": ""}},
		{ID: "ralph-nometa", Title: "No metadata"},
	}

	got := SkippedTasks(open)

	want := []SkippedTaskInfo{{
		ID: "ralph-skip", Title: "Skipped one", Reason: SkipVerificationRejected, Detail: "AC 2 unmet", Count: 3,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SkippedTasks() = %+v, want %+v", got, want)
	}
}

// Proves: a missing or unparseable skip_count reads as zero rather than
// dropping the bead from triage.
func TestSkippedTasks_UnparseableOrMissingCountIsZero(t *testing.T) {
	open := []OpenTaskInfo{
		{ID: "ralph-a", Metadata: map[string]string{"skip_reason": "stagnation", "skip_count": "lots"}},
		{ID: "ralph-b", Metadata: map[string]string{"skip_reason": "stagnation"}},
	}

	got := SkippedTasks(open)

	if len(got) != 2 || got[0].Count != 0 || got[1].Count != 0 {
		t.Errorf("SkippedTasks() = %+v, want two entries with Count 0", got)
	}
}
