package tasks

import (
	"slices"
	"testing"
	"time"
)

// Proves: UnauditedClosures lists every loop closure the audit has not yet
// covered, however long ago it closed, so nothing ages out unaudited; it
// excludes other assignees and beads already stamped audited.
func TestUnauditedClosures_FiltersAssigneeAndAuditedMetadata(t *testing.T) {
	now := time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC)

	closed := []ClosedTaskInfo{
		{ID: "ralph-recent", Assignee: "ralph-loop", ClosedAt: now.Add(-1 * time.Hour), Metadata: nil},
		{ID: "ralph-self-work", Assignee: "ralph-task", ClosedAt: now.Add(-1 * time.Hour), Metadata: nil},
		{ID: "ralph-old", Assignee: "ralph-loop", ClosedAt: now.Add(-30 * 24 * time.Hour), Metadata: nil},
		{ID: "ralph-already-audited", Assignee: "ralph-loop", ClosedAt: now.Add(-40 * 24 * time.Hour), Metadata: map[string]string{AuditedKey: "1720180800"}},
	}

	got := UnauditedClosures(closed, "ralph-loop")

	var ids []string
	for _, c := range got {
		ids = append(ids, c.ID)
	}
	if !slices.Equal(ids, []string{"ralph-recent", "ralph-old"}) {
		t.Errorf("UnauditedClosures() ids = %v, want [ralph-recent ralph-old]", ids)
	}
}

// Proves: the audit runs once enough closures have piled up to look at
// together, even if they are all recent.
func TestAuditDue_WhenEnoughClosuresPileUp(t *testing.T) {
	now := time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC)
	recent := make([]ClosedTaskInfo, AuditDueClosures)
	for i := range recent {
		recent[i] = ClosedTaskInfo{ID: "ralph-recent", ClosedAt: now.Add(-1 * time.Hour)}
	}

	if !AuditDue(recent, now) {
		t.Errorf("AuditDue(%d recent closures) = false, want true", len(recent))
	}
	if AuditDue(recent[:AuditDueClosures-1], now) {
		t.Errorf("AuditDue(%d recent closures) = true, want false", AuditDueClosures-1)
	}
}

// Proves: the audit runs once the oldest unaudited closure has waited past the
// age threshold, even if only a few have piled up, so a quiet project still
// gets audited.
func TestAuditDue_WhenOldestHasWaitedTooLong(t *testing.T) {
	now := time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC)
	old := []ClosedTaskInfo{{ID: "ralph-old", ClosedAt: now.Add(-AuditDueAge - time.Hour)}}
	young := []ClosedTaskInfo{{ID: "ralph-young", ClosedAt: now.Add(-AuditDueAge + time.Hour)}}

	if !AuditDue(old, now) {
		t.Error("AuditDue(one closure past the age threshold) = false, want true")
	}
	if AuditDue(young, now) {
		t.Error("AuditDue(one closure inside the age threshold) = true, want false")
	}
	if AuditDue(nil, now) {
		t.Error("AuditDue(no closures) = true, want false")
	}
}

// Proves: UnauditedClosures applies no result-count cap of its own — passing
// a 60-item closed set (larger than bd list's default 50-result truncation)
// returns all 60 matching beads, unaffected by that unrelated CLI default.
func TestUnauditedClosures_UnaffectedByDefaultListLimit(t *testing.T) {
	now := time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC)

	closed := make([]ClosedTaskInfo, 60)
	for i := range closed {
		closed[i] = ClosedTaskInfo{
			ID:       "ralph-bulk",
			Assignee: "ralph-loop",
			ClosedAt: now.Add(-1 * time.Hour),
		}
	}

	got := UnauditedClosures(closed, "ralph-loop")

	if len(got) != 60 {
		t.Errorf("UnauditedClosures() = %d items, want 60 (no implicit truncation)", len(got))
	}
}

// Proves: UnauditedClosures returns nothing when no closures qualify, so the
// audit can never be due.
func TestUnauditedClosures_EmptyWhenNothingQualifies(t *testing.T) {
	got := UnauditedClosures(nil, "ralph-loop")

	if len(got) != 0 {
		t.Errorf("UnauditedClosures(nil, ...) = %d items, want 0", len(got))
	}
}

// Proves: UnauditedClosures derives an audit floor from the data — the
// minimum ClosedAt among assignee-matching beads carrying the
// "audited" metadata key. An unstamped bead closed before that floor is
// treated as already handled (from the retired last-audit.timestamp era)
// and excluded, even though it is otherwise unstamped.
func TestUnauditedClosures_FloorAppliedExcludesPreFloorUnstamped(t *testing.T) {
	now := time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC)

	closed := []ClosedTaskInfo{
		{ID: "ralph-pre-floor-unstamped", Assignee: "ralph-loop", ClosedAt: now.Add(-60 * time.Hour), Metadata: nil},
		{ID: "ralph-floor-stamped", Assignee: "ralph-loop", ClosedAt: now.Add(-48 * time.Hour), Metadata: map[string]string{AuditedKey: "1"}},
		{ID: "ralph-post-floor-unstamped", Assignee: "ralph-loop", ClosedAt: now.Add(-24 * time.Hour), Metadata: nil},
	}

	got := UnauditedClosures(closed, "ralph-loop")

	if len(got) != 1 {
		t.Fatalf("UnauditedClosures() = %d items, want 1: %+v", len(got), got)
	}
	if got[0].ID != "ralph-post-floor-unstamped" {
		t.Errorf("UnauditedClosures()[0].ID = %q, want ralph-post-floor-unstamped", got[0].ID)
	}
}

// Proves: with no stamped bead there is no floor — every unstamped closure
// surfaces,
// including ones closed well before any other bead in the set.
func TestUnauditedClosures_NoFloorWhenNoStampedBead(t *testing.T) {
	now := time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC)

	closed := []ClosedTaskInfo{
		{ID: "ralph-earliest", Assignee: "ralph-loop", ClosedAt: now.Add(-70 * time.Hour), Metadata: nil},
		{ID: "ralph-latest", Assignee: "ralph-loop", ClosedAt: now.Add(-1 * time.Hour), Metadata: nil},
	}

	got := UnauditedClosures(closed, "ralph-loop")

	if len(got) != 2 {
		t.Fatalf("UnauditedClosures() = %d items, want 2: %+v", len(got), got)
	}
}

// Proves: an unstamped bead closed at or after the floor still surfaces —
// the floor excludes only strictly-earlier closures, and a stamped bead
// never surfaces regardless of its position relative to the floor.
func TestUnauditedClosures_UnstampedAtFloorStillSurfaces(t *testing.T) {
	now := time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC)
	floorTime := now.Add(-48 * time.Hour)

	closed := []ClosedTaskInfo{
		{ID: "ralph-floor-stamped", Assignee: "ralph-loop", ClosedAt: floorTime, Metadata: map[string]string{AuditedKey: "1"}},
		{ID: "ralph-at-floor-unstamped", Assignee: "ralph-loop", ClosedAt: floorTime, Metadata: nil},
	}

	got := UnauditedClosures(closed, "ralph-loop")

	if len(got) != 1 {
		t.Fatalf("UnauditedClosures() = %d items, want 1: %+v", len(got), got)
	}
	if got[0].ID != "ralph-at-floor-unstamped" {
		t.Errorf("UnauditedClosures()[0].ID = %q, want ralph-at-floor-unstamped", got[0].ID)
	}
}
