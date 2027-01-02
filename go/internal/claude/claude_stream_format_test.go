package claude

import (
	"fmt"
	"github.com/brokenalarms/ralph/internal/logging"
	"strings"
	"testing"
	"time"
)

func fixedClock(ts string) func() time.Time {
	parsed, _ := time.Parse("15:04:05", ts)
	return func() time.Time { return parsed }
}

// Verifies that timestamps appear at the front of lines, only when the
// second changes from the previous line. First line always gets a timestamp.
func TestStreamFormatter_TimestampAtFront(t *testing.T) {
	sec := 0
	f := &StreamFormatter{Fmt: logging.LineFormatter{Clock: func() time.Time {
		return time.Date(2026, 1, 1, 15, 57, 20+sec, 0, time.UTC)
	}}}

	// First line: always gets timestamp at front.
	lines1 := f.FormatOutput("[Edit] claude_stream.go")
	if len(lines1) != 1 {
		t.Fatalf("first line: expected 1 line, got %d", len(lines1))
	}
	plain1 := ansiRe.ReplaceAllString(lines1[0], "")
	if !strings.HasPrefix(plain1, "15:57:20 ") {
		t.Errorf("first line should start with timestamp, got: %q", plain1)
	}
	if !strings.Contains(plain1, "[r] [Edit] claude_stream.go") {
		t.Errorf("first line should contain content, got: %q", plain1)
	}

	lines2 := f.FormatOutput("[Edit] claude_stream.go")
	if len(lines2) != 1 {
		t.Fatalf("second line: expected 1 line, got %d", len(lines2))
	}
	plain2 := ansiRe.ReplaceAllString(lines2[0], "")
	if !strings.HasPrefix(plain2, "15:57:20 ") {
		t.Errorf("same-second line should start with timestamp, got: %q", plain2)
	}

	sec = 3
	lines3 := f.FormatOutput("[Read] claude_stream.go")
	if len(lines3) != 1 {
		t.Fatalf("third line: expected 1 line, got %d", len(lines3))
	}
	plain3 := ansiRe.ReplaceAllString(lines3[0], "")
	if !strings.HasPrefix(plain3, "15:57:23 ") {
		t.Errorf("different-second line should start with timestamp, got: %q", plain3)
	}
}

// Verifies that a line in the same second as the one before still carries
// its own timestamp.
func TestStreamFormatter_SameSecond_StillStamped(t *testing.T) {
	ts := "14:30:00"
	f := &StreamFormatter{Fmt: logging.LineFormatter{Clock: fixedClock(ts)}}

	lines1 := f.FormatOutput("first line")
	lines2 := f.FormatOutput("second line")

	if len(lines1) != 1 || len(lines2) != 1 {
		t.Fatalf("expected 1 line each, got %d and %d", len(lines1), len(lines2))
	}
	plain1 := ansiRe.ReplaceAllString(lines1[0], "")
	plain2 := ansiRe.ReplaceAllString(lines2[0], "")

	if !strings.HasPrefix(plain1, ts+" ") {
		t.Errorf("first line should start with timestamp, got: %q", plain1)
	}
	if !strings.HasPrefix(plain2, ts+" ") {
		t.Errorf("same-second line should start with timestamp, got: %q", plain2)
	}
}

// Verifies that every one of many lines in the same second is stamped.
func TestStreamFormatter_ManySameSecond(t *testing.T) {
	ts := "14:30:00"
	f := &StreamFormatter{Fmt: logging.LineFormatter{Clock: fixedClock(ts)}}

	for i := 0; i < 5; i++ {
		lines := f.FormatOutput(fmt.Sprintf("line %d", i))
		if len(lines) != 1 {
			t.Fatalf("line %d: expected 1 line, got %d", i, len(lines))
		}
		plain := ansiRe.ReplaceAllString(lines[0], "")
		if !strings.HasPrefix(plain, ts+" ") {
			t.Errorf("line %d should start with timestamp, got: %q", i, plain)
		}
	}
}

// Verifies that each line with a different second gets a leading timestamp.
func TestStreamFormatter_DifferentSeconds_EachGetsTimestamp(t *testing.T) {
	sec := 0
	f := &StreamFormatter{Fmt: logging.LineFormatter{Clock: func() time.Time {
		sec++
		return time.Date(2026, 1, 1, 14, 30, sec, 0, time.UTC)
	}}}

	lines1 := f.FormatOutput("first line")
	lines2 := f.FormatOutput("second line")

	if len(lines1) != 1 {
		t.Fatalf("first call: expected 1 line, got %d", len(lines1))
	}
	if len(lines2) != 1 {
		t.Fatalf("second call: expected 1 line, got %d", len(lines2))
	}
	plain1 := ansiRe.ReplaceAllString(lines1[0], "")
	plain2 := ansiRe.ReplaceAllString(lines2[0], "")
	if !strings.HasPrefix(plain1, "14:30:01 ") {
		t.Errorf("first line should start with 14:30:01, got: %q", plain1)
	}
	if !strings.HasPrefix(plain2, "14:30:02 ") {
		t.Errorf("second line should start with 14:30:02, got: %q", plain2)
	}
}

// Verifies that FormatOutput returns lines immediately (no buffering).
func TestStreamFormatter_FormatOutput_ReturnsImmediately(t *testing.T) {
	ts := "14:30:00"
	f := &StreamFormatter{Fmt: logging.LineFormatter{Clock: fixedClock(ts)}}

	lines := f.FormatOutput("hello world")
	if len(lines) != 1 {
		t.Fatalf("FormatOutput should return 1 line immediately, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if !strings.Contains(plain, "[r] hello world") {
		t.Errorf("line should contain content, got: %q", plain)
	}
	if !strings.HasPrefix(plain, ts+" ") {
		t.Errorf("line should start with timestamp, got: %q", plain)
	}
}

// Verifies that long prose lines pass through at full length — no truncation.
func TestFormatOutput_LongProseNotTruncated(t *testing.T) {
	f := &StreamFormatter{}
	longProse := strings.Repeat("Now I understand the current state and will analyze ", 5)
	lines := f.FormatOutput(longProse)

	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if !strings.Contains(plain, longProse) {
		t.Errorf("long prose should pass through untruncated, got: %q", plain)
	}
	if strings.Contains(plain, "…") {
		t.Errorf("long prose should not have ellipsis, got: %q", plain)
	}
}

// Verifies that long tool call lines pass through at full length — no truncation.
func TestFormatOutput_LongToolLinesNotTruncated(t *testing.T) {
	f := &StreamFormatter{}
	longToolLine := "[Edit] " + strings.Repeat("/very/long/path/to/some/deeply/nested/", 5) + "file.go"
	lines := f.FormatOutput(longToolLine)

	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if !strings.Contains(plain, "file.go") {
		t.Errorf("long tool line should pass through untruncated, got: %q", plain)
	}
	if strings.Contains(plain, "…") {
		t.Errorf("long tool line should not have ellipsis, got: %q", plain)
	}
}

// Verifies that diagnosis lines (ISSUE:/FIX:) are NOT truncated since they
// contain critical information about the root cause and fix.
func TestFormatOutput_DoesNotTruncateDiagnosis(t *testing.T) {
	f := &StreamFormatter{}
	longDiag := "ISSUE: " + strings.Repeat("the configuration is completely broken because ", 5)
	lines := f.FormatOutput(longDiag)

	// Diagnosis produces 2 lines: banner + content.
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines for diagnosis, got %d: %v", len(lines), lines)
	}
	plain := ansiRe.ReplaceAllString(lines[1], "")
	if !strings.Contains(plain, "completely broken") {
		t.Errorf("diagnosis content should not be truncated, got: %q", plain)
	}
}

// Verifies that signal lines in FormatOutput get [signal] prefix instead of [r] [Bash].
func TestFormatOutput_SignalLine(t *testing.T) {
	f := &StreamFormatter{}
	lines := f.FormatOutput(`[StructuredOutput] changed: Working on feature`)
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if !strings.Contains(plain, "[signal]") {
		t.Errorf("signal write should show [signal] prefix, got: %q", plain)
	}
	if strings.Contains(plain, "[StructuredOutput]") {
		t.Errorf("signal write should not show the raw tool name, got: %q", plain)
	}
	if !strings.Contains(plain, "changed") {
		t.Errorf("signal write should show the outcome, got: %q", plain)
	}
}

// Verifies that signal lines get yellow color applied to the [signal] tag.
func TestFormatOutput_SignalLineYellow(t *testing.T) {
	f := &StreamFormatter{}
	lines := f.FormatOutput(`[StructuredOutput] changed: task done`)
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	if !strings.Contains(lines[0], "\033[0;33m") {
		t.Errorf("signal line should contain yellow ANSI code, got: %q", lines[0])
	}
}

// Verifies that short prose lines are not truncated or modified.
func TestFormatOutput_ShortProseUnchanged(t *testing.T) {
	f := &StreamFormatter{}
	lines := f.FormatOutput("Reading the config file")

	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if !strings.Contains(plain, "[r] Reading the config file") {
		t.Errorf("short prose should pass through unchanged, got: %q", plain)
	}
	if strings.HasSuffix(plain, "…") {
		t.Errorf("short prose should not have ellipsis, got: %q", plain)
	}
}

// Verifies that consecutive identical signal lines are deduplicated —
// Claude's stream-json emits the same Bash tool call across multiple events,
// so without dedup the same [signal] line appears 2-3 times in the log.
func TestFormatOutput_DeduplicatesSignalLines(t *testing.T) {
	f := &StreamFormatter{}
	signalLine := `[StructuredOutput] changed: Working on feature X`

	lines1 := f.FormatOutput(signalLine)
	if len(lines1) != 1 {
		t.Fatalf("first signal call: expected 1 line, got %d", len(lines1))
	}

	// Second identical call should be suppressed.
	lines2 := f.FormatOutput(signalLine)
	if len(lines2) != 0 {
		t.Errorf("duplicate signal should be suppressed, got %d lines: %v", len(lines2), lines2)
	}

	// Third identical call should also be suppressed.
	lines3 := f.FormatOutput(signalLine)
	if len(lines3) != 0 {
		t.Errorf("third duplicate signal should be suppressed, got %d lines: %v", len(lines3), lines3)
	}
}

// Verifies that different signal lines are NOT suppressed — only exact
// consecutive duplicates are filtered.
func TestFormatOutput_DifferentSignalsNotSuppressed(t *testing.T) {
	f := &StreamFormatter{}

	lines1 := f.FormatOutput(`[StructuredOutput] changed: task A`)
	if len(lines1) != 1 {
		t.Fatalf("first signal: expected 1 line, got %d", len(lines1))
	}

	lines2 := f.FormatOutput(`[StructuredOutput] changed: task B`)
	if len(lines2) != 1 {
		t.Fatalf("different signal: expected 1 line, got %d", len(lines2))
	}
}

// Verifies that when workDir is set, absolute paths in tool use lines are
// shortened to relative paths (strips the worktree prefix).
func TestFormatOutput_ShortensAbsolutePaths(t *testing.T) {
	f := &StreamFormatter{
		workDir: "/Users/daniel/Developer/ralph/.ralph/worktrees/ralph-20260323-01",
	}

	lines := f.FormatOutput("[Edit] /Users/daniel/Developer/ralph/.ralph/worktrees/ralph-20260323-01/go/internal/claude/claude_stream.go")

	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if strings.Contains(plain, "/Users/daniel") {
		t.Errorf("should not contain absolute path, got: %q", plain)
	}
	if !strings.Contains(plain, "go/internal/claude/claude_stream.go") {
		t.Errorf("should contain relative path, got: %q", plain)
	}
}

// Verifies that path shortening also applies to non-tool prose lines
// (e.g. when Claude mentions a file path in reasoning text).
func TestFormatOutput_ShortensProsePaths(t *testing.T) {
	f := &StreamFormatter{
		workDir: "/tmp/worktree",
	}

	lines := f.FormatOutput("Reading file /tmp/worktree/src/main.go for context")

	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if strings.Contains(plain, "/tmp/worktree/") {
		t.Errorf("should strip workDir prefix, got: %q", plain)
	}
	if !strings.Contains(plain, "src/main.go") {
		t.Errorf("should keep relative path, got: %q", plain)
	}
}

// Verifies that when workDir is empty, paths are left unchanged.
func TestFormatOutput_NoWorkDir_PathsUnchanged(t *testing.T) {
	f := &StreamFormatter{}

	lines := f.FormatOutput("[Edit] /absolute/path/to/file.go")

	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if !strings.Contains(plain, "/absolute/path/to/file.go") {
		t.Errorf("path should be unchanged when workDir empty, got: %q", plain)
	}
}

// Verifies that StreamFormatter strips markdown via the shared Format path,
// confirming it uses the same formatting code path as Logger.
func TestFormatOutput_StripsMarkdown(t *testing.T) {
	f := &StreamFormatter{}
	lines := f.FormatOutput("Reading **important** config")
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	plain := ansiRe.ReplaceAllString(lines[0], "")
	if strings.Contains(plain, "**important**") {
		t.Error("FormatOutput should strip markdown via shared Format path")
	}
	if !strings.Contains(plain, "Reading important config") {
		t.Errorf("stripped content missing, got: %q", plain)
	}
}

// Verifies that dedup persists across intervening non-signal lines — the
// same Bash command appears in multiple Claude stream events seconds apart,
// often with non-signal content between them.
func TestFormatOutput_SignalDedupPersistsAcrossNonSignal(t *testing.T) {
	f := &StreamFormatter{}
	signalLine := `[StructuredOutput] changed: task done`

	lines1 := f.FormatOutput(signalLine)
	if len(lines1) != 1 {
		t.Fatalf("first signal: expected 1 line, got %d", len(lines1))
	}

	f.FormatOutput("Reading some file")

	// Same signal again after intervening output — still suppressed.
	lines3 := f.FormatOutput(signalLine)
	if len(lines3) != 0 {
		t.Errorf("same signal after non-signal should still be suppressed, got %d lines", len(lines3))
	}
}

// Verifies the heartbeat's view of a tool call carries words, never code:
// the agent's description, else the touched file's base name, else nothing.
func TestLatestToolActivity_NamesSubjectNotCode(t *testing.T) {
	cases := []struct {
		line string
		want toolActivity
	}{
		{`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"swift build 2>&1 | grep error","description":"Build and show errors"}}]}}`,
			toolActivity{Name: "Bash", Subject: "Build and show errors"}},
		{`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/w/Sources/NoteRow.swift","old_string":"a","new_string":"b"}}]}}`,
			toolActivity{Name: "Edit", Subject: "NoteRow.swift"}},
		{`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep","input":{"pattern":"func \\w+\\(\\)"}}]}}`,
			toolActivity{Name: "Grep"}},
		{`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/a.go"}},{"type":"tool_use","name":"Bash","input":{"command":"ls"}}]}}`,
			toolActivity{Name: "Bash"}},
	}
	for _, c := range cases {
		got, ok := latestToolActivity(c.line)
		if !ok || got != c.want {
			t.Errorf("latestToolActivity(%s) = %+v, %v; want %+v", c.line, got, ok, c.want)
		}
	}
	if _, ok := latestToolActivity(`{"type":"content_block_delta","delta":{"text":"hi"}}`); ok {
		t.Error("a text delta is not a tool call")
	}
}
