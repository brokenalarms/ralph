package logging

import (
	"regexp"
	"strings"
	"time"
)

// TSWidth is the visible width of the timestamp prefix: "HH:MM:SS " (9 chars).
const TSWidth = 9

// LineFormatter is the single source of truth for log line formatting.
// Both the orchestrator Logger and the agent StreamFormatter use it to
// ensure consistent timestamp placement and color.
type LineFormatter struct {
	Clock func() time.Time
}

func (f *LineFormatter) now() time.Time {
	if f.Clock != nil {
		return f.Clock()
	}
	return time.Now()
}

// FormatLine prepends a dim timestamp to every log entry, so any line read
// on its own says when it happened.
func (f *LineFormatter) FormatLine(content string) string {
	return Dim + f.now().Format("15:04:05") + Reset + " " + content
}

// FormatContinuation pads a later line of a multi-line entry to the
// timestamp's width, so it reads as part of the stamped line above it.
func (f *LineFormatter) FormatContinuation(content string) string {
	return strings.Repeat(" ", TSWidth) + content
}

// Format applies shared content formatting (markdown stripping) and timestamp,
// producing a complete log line. This is the single formatting path used by
// both orchestrator (Logger) and agent (StreamFormatter) output.
func (f *LineFormatter) Format(content string) string {
	return f.FormatLine(FormatContent(content))
}

var mdBoldRe = regexp.MustCompile(`\*\*(.+?)\*\*`)

// StripMarkdown removes markdown formatting from text for clean terminal output.
func StripMarkdown(s string) string {
	return mdBoldRe.ReplaceAllString(s, "$1")
}

// FormatContent applies shared content formatting that all regular log output
// passes through, regardless of source. Visual separators (Phase, Separator)
// bypass this and use FormatLine directly.
func FormatContent(content string) string {
	return StripMarkdown(content)
}
