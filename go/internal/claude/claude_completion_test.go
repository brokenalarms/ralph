package claude

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/brokenalarms/ralph/internal/testutil"
)

// parseCompletion is the only reader of the agent's structured result, so it
// decides whether an iteration counts as finished. These cases prove that only
// a successful, schema-valid result event is a completion — anything else
// (no result, an error result, a missing or unknown outcome) must not reach
// verification or ship.
func TestParseCompletion(t *testing.T) {
	tests := []struct {
		name      string
		log       string
		ok        bool
		outcome   Outcome
		summary   string
		sessionID string
	}{
		{
			name:    "changed outcome",
			log:     `{"type":"assistant"}` + "\n" + resultEventLine(OutcomeChanged, " fixed it ", "s1"),
			ok:      true,
			outcome: OutcomeChanged,
			summary: "fixed it",
		},
		{
			name:    "no code needed outcome",
			log:     resultEventLine(OutcomeNoCodeNeeded, "already fixed", "s1"),
			ok:      true,
			outcome: OutcomeNoCodeNeeded,
			summary: "already fixed",
		},
		{
			name: "no result event",
			log:  `{"type":"assistant"}` + "\nplain text\n",
		},
		{
			name: "error result",
			log:  `{"type":"result","subtype":"error_max_turns","is_error":true,"session_id":"s1"}`,
		},
		{
			name: "success without structured output",
			log:  `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"done"}`,
		},
		{
			name: "unknown outcome",
			log:  `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","structured_output":{"outcome":"maybe","summary":"x"}}`,
		},
		{
			name:      "first completion wins",
			log:       resultEventLine(OutcomeNoCodeNeeded, "first", "s1") + "\n" + resultEventLine(OutcomeChanged, "second", "s2"),
			ok:        true,
			outcome:   OutcomeNoCodeNeeded,
			summary:   "first",
			sessionID: "s1",
		},
		{
			name: "completion followed by the null result a stopped session appends",
			log: `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":2,"session_id":"s0"}` + "\n" +
				resultEventLine(OutcomeChanged, "delivered", "s1") + "\n" +
				`{"type":"result","subtype":"success","is_error":false,"session_id":"s1","structured_output":null}`,
			ok:        true,
			outcome:   OutcomeChanged,
			summary:   "delivered",
			sessionID: "s1",
		},
		{
			name: "only result has null structured output",
			log:  `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","structured_output":null}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, ok := parseCompletion(tc.log)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			if c.Outcome != tc.outcome || c.Summary != tc.summary {
				t.Errorf("got (%q, %q), want (%q, %q)", c.Outcome, c.Summary, tc.outcome, tc.summary)
			}
			if tc.sessionID != "" && c.SessionID != tc.sessionID {
				t.Errorf("SessionID = %q, want %q", c.SessionID, tc.sessionID)
			}
		})
	}
}

// When verification rejects a completion, the run must not report
// Completed — the loop would otherwise ship rejected work — and must flag
// VerificationFailed while keeping the session ID so the session can be
// resumed with the rejection.
func TestRun_OnCompleteRejectionIsNotCompleted(t *testing.T) {
	dir := t.TempDir()
	rawLog := filepath.Join(dir, "raw.log")
	runner := Runner{Logger: &testLogger{}}

	called := false
	cfg := RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       rawLog,
		PollInterval: 50 * time.Millisecond,
		OnComplete: func(c Completion) bool {
			called = true
			want := Completion{Outcome: OutcomeChanged, Summary: "did the thing", SessionID: "sess-test"}
			if c != want {
				t.Errorf("OnComplete completion = %+v, want %+v", c, want)
			}
			return false
		},
	}

	name, args := completingAgent("", OutcomeChanged, "did the thing")
	result := runWithCommand(t, &runner, cfg, name, args...)

	if !called {
		t.Fatal("expected OnComplete to run for a changed outcome")
	}
	if result.Completed {
		t.Error("expected Completed=false after verification rejected the completion")
	}
	if !result.VerificationFailed || !result.OnCompleteUsed {
		t.Errorf("expected VerificationFailed and OnCompleteUsed, got %+v", result)
	}
	if result.SessionID != "sess-test" {
		t.Errorf("SessionID = %q, want sess-test", result.SessionID)
	}
}

// A Ctrl-C (Ctx cancelled) during verification cuts OnComplete short so it
// returns false; that must surface as Interrupted, not as a verification
// rejection, so the loop does not report the interruption as a failed review.
func TestRun_CancelledCtxDuringOnCompleteIsInterruptedNotRejected(t *testing.T) {
	dir := t.TempDir()
	logger := &testLogger{}
	runner := Runner{Logger: logger}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       filepath.Join(dir, "raw.log"),
		PollInterval: 50 * time.Millisecond,
		Ctx:          ctx,
		OnComplete: func(c Completion) bool {
			cancel()
			return false
		},
	}

	name, args := completingAgent("", OutcomeChanged, "did the thing")
	result := runWithCommand(t, &runner, cfg, name, args...)

	if !result.Interrupted {
		t.Errorf("expected Interrupted, got %+v", result)
	}
	if result.VerificationFailed || result.Completed {
		t.Errorf("interrupted run must be neither VerificationFailed nor Completed, got %+v", result)
	}
	for _, line := range logger.logs {
		if strings.Contains(line, "Verification rejected") {
			t.Errorf("interruption logged as a rejection: %q", line)
		}
	}
}

// A run ralph killed (idle timeout here) never counts as a completion, even
// if a result event happens to be in the log — the agent did not finish its
// turn on its own terms.
func TestRun_KilledRunIgnoresResultEvent(t *testing.T) {
	dir := t.TempDir()
	rawLog := filepath.Join(dir, "raw.log")
	runner := Runner{Logger: &testLogger{}}

	cfg := RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       rawLog,
		PollInterval: 50 * time.Millisecond,
		Timeouts:     Timeouts{Idle: 200 * time.Millisecond},
	}

	appendResultEvent(rawLog, OutcomeChanged, "stale")
	result := runWithCommand(t, &runner, cfg, "sleep", "5")

	if !result.IdleTimeout {
		t.Fatalf("expected the idle timeout to fire, got %+v", result)
	}
	if result.Completed {
		t.Error("a killed run must not report Completed")
	}
}

// The stream log shows the agent's completion as a [signal] line so the
// operator sees the outcome and summary, replacing the old echo-to-file line.
func TestFormatOutput_StructuredOutputShownAsSignal(t *testing.T) {
	text := formatToolUse(streamContent{
		Type:  "tool_use",
		Name:  structuredOutputTool,
		Input: map[string]interface{}{"outcome": "changed", "summary": "fixed the parser\nmore detail"},
	})
	f := &StreamFormatter{hideVerboseOnly: true}
	lines := f.FormatOutput(text)
	if len(lines) != 1 {
		t.Fatalf("expected one line, got %v", lines)
	}
	got := ansiRe.ReplaceAllString(lines[0], "")
	if !strings.Contains(got, "[signal] changed: fixed the parser") {
		t.Errorf("unexpected line %q", got)
	}
}

// An agent that ends its turn exits on its own, so its last events can land
// after the final poll tick. The poll interval here is longer than the
// process lifetime, so no tick ever scans the log: the status event is only
// logged, and the trailing compaction only classified, if the exit path
// drains the remaining lines.
func TestRun_DrainsEventsWrittenJustBeforeExit(t *testing.T) {
	dir := t.TempDir()
	rawLog := filepath.Join(dir, "raw.log")
	log := &testLogger{}
	runner := Runner{Logger: log}

	cfg := RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       rawLog,
		PollInterval: 30 * time.Second,
	}

	result := runWithCommand(t, &runner, cfg, "sh", "-c", `printf '%s\n%s\n' "$0" "$1"`,
		`{"type":"system","subtype":"status","status":"connected"}`,
		`{"type":"system","subtype":"status","status":"compacting"}`)

	found := false
	for _, msg := range log.logs {
		if strings.Contains(msg, "Claude system status") && strings.Contains(msg, "connected") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected the trailing status event to be logged, got: %v", log.logs)
	}
	if !result.Compacted {
		t.Errorf("expected a trailing compaction event to classify the run as Compacted, got %+v", result)
	}
}

// A run that hits the configured --max-budget-usd spend cap ends with an
// error_max_budget_usd result event. The loop must see it as a typed
// BudgetExhausted outcome (so it skips instead of retrying into the same
// cap), and it is never a completion.
func TestRun_BudgetExhaustedResultIsTypedOutcome(t *testing.T) {
	dir := t.TempDir()
	rawLog := filepath.Join(dir, "raw.log")
	runner := Runner{Logger: &testLogger{}}
	cfg := RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       rawLog,
		PollInterval: 50 * time.Millisecond,
	}

	event := `{"type":"result","subtype":"error_max_budget_usd","is_error":true,"terminal_reason":"budget_exhausted","structured_output":null,"total_cost_usd":0.0042934,"result":null}`
	result := runWithCommand(t, &runner, cfg, "sh", "-c", `printf '%s\n' "$0"; exit 1`, event)

	if !result.BudgetExhausted {
		t.Fatalf("expected BudgetExhausted, got %+v", result)
	}
	if result.Completed {
		t.Error("a budget-exhausted run must not report Completed")
	}
}

// Resuming a session the CLI no longer knows ends with an error result that
// ran zero turns. The fix loop relies on that being a typed ResumeFailed
// result so it can fall back to a cold fix agent instead of treating the
// resume as a fix attempt that did not complete. The same error from a run
// that was not a resume, or a resumed run that failed after doing work, is
// an ordinary non-completion.
func TestRun_ResumeFailedIsTypedOutcome(t *testing.T) {
	const unknownSession = `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,"session_id":"11111111-2222-4333-8444-555555555555"}`
	const failedMidRun = `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":3,"session_id":"sess-test"}`

	tests := []struct {
		name            string
		resumeSessionID string
		event           string
		wantFailed      bool
	}{
		{name: "resume of unknown session", resumeSessionID: "11111111-2222-4333-8444-555555555555", event: unknownSession, wantFailed: true},
		{name: "same error without a resume", event: unknownSession},
		{name: "resumed run that failed after running turns", resumeSessionID: "sess-test", event: failedMidRun},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runner := Runner{Logger: &testLogger{}}
			cfg := RunConfig{
				WorkDir:         dir,
				RalphDir:        dir,
				Prompt:          "test",
				RawLog:          filepath.Join(dir, "raw.log"),
				PollInterval:    50 * time.Millisecond,
				ResumeSessionID: tc.resumeSessionID,
			}

			result := runWithCommand(t, &runner, cfg, "sh", "-c", `printf '%s\n%s\n' "$0" "$1"; exit 1`,
				"No conversation found with session ID: 11111111-2222-4333-8444-555555555555", tc.event)

			if result.ResumeFailed != tc.wantFailed {
				t.Errorf("ResumeFailed = %v, want %v (%+v)", result.ResumeFailed, tc.wantFailed, result)
			}
			if result.Completed {
				t.Error("an error result must not report Completed")
			}
		})
	}
}

// A run ralph kills before the agent finishes (user feedback here) has no
// structured completion, but its session can still be resumed. The loop needs
// that session's ID to continue the interrupted iteration, so the result must
// carry the ID from the run's first stream event.
func TestRun_KilledRunReportsSessionID(t *testing.T) {
	dir := t.TempDir()
	rawLog := filepath.Join(dir, "raw.log")
	feedbackFile := filepath.Join(dir, "feedback")

	feedbackSent := make(chan struct{})
	go func() {
		defer close(feedbackSent)
		testutil.WaitFor(t, 10*time.Second, "the agent's first stream event", func() bool {
			data, _ := os.ReadFile(rawLog)
			return strings.Contains(string(data), "sess-killed")
		})
		if err := os.WriteFile(feedbackFile, nil, 0o644); err != nil {
			t.Error(err)
		}
	}()

	runner := Runner{
		Logger: &testLogger{},
		CmdFactory: func(cfg RunConfig, raw *os.File) *exec.Cmd {
			cmd := exec.Command("sh", "-c", `printf '%s\n' "$0"; sleep 5`,
				`{"type":"system","subtype":"init","cwd":"/work","session_id":"sess-killed"}`)
			cmd.Dir = cfg.WorkDir
			cmd.Stdout = raw
			cmd.Stderr = raw
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			return cmd
		},
	}

	result, err := runner.Run(RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       rawLog,
		PollInterval: 50 * time.Millisecond,
		FeedbackFile: feedbackFile,
	})
	<-feedbackSent
	if err != nil {
		t.Fatal(err)
	}

	if !result.FeedbackKill || result.Completed {
		t.Fatalf("expected a feedback-killed, uncompleted run, got %+v", result)
	}
	if result.SessionID != "sess-killed" {
		t.Errorf("SessionID = %q, want sess-killed", result.SessionID)
	}
}

// An agent can deliver its structured completion and still not exit, because
// a background task it started (e.g. a test run) keeps the process alive. The
// run must end on that completion — not wait for the idle watchdog to kill the
// agent and discard the result — and must take the agent's background task
// down with it.
func TestRun_CompletionStopsAgentKeptAliveByBackgroundTask(t *testing.T) {
	dir := t.TempDir()
	rawLog := filepath.Join(dir, "raw.log")
	agentPidFile := filepath.Join(dir, "agent.pid")
	childPidFile := filepath.Join(dir, "child.pid")
	runner := Runner{Logger: &testLogger{}}
	idle := 3 * time.Second
	cfg := RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       rawLog,
		PollInterval: 50 * time.Millisecond,
		Timeouts:     Timeouts{Idle: idle},
	}

	script := `echo $$ > "$1"; sleep 30 & echo $! > "$2"; printf '%s\n' "$0"; wait`
	start := time.Now()
	result := runWithCommand(t, &runner, cfg, "sh", "-c", script,
		resultEventLine(OutcomeNoCodeNeeded, "already fixed", "sess-bg"), agentPidFile, childPidFile)
	elapsed := time.Since(start)

	if !result.Completed || result.IdleTimeout {
		t.Fatalf("expected a completed run without idle timeout, got %+v", result)
	}
	if result.Summary != "already fixed" || result.SessionID != "sess-bg" {
		t.Errorf("got summary %q session %q, want the delivered completion", result.Summary, result.SessionID)
	}
	if elapsed >= idle {
		t.Errorf("run took %s, want it to end before the %s idle timeout", elapsed, idle)
	}
	testutil.WaitProcessGone(t, 2*time.Second, strings.TrimSpace(readFile(t, agentPidFile)))
	testutil.WaitProcessGone(t, 2*time.Second, strings.TrimSpace(readFile(t, childPidFile)))
}

// Only a valid completion ends the run early. A result event without
// structured output leaves the agent running until it exits or a kill
// condition fires, exactly as before.
func TestRun_InvalidResultEventDoesNotStopAgent(t *testing.T) {
	dir := t.TempDir()
	rawLog := filepath.Join(dir, "raw.log")
	runner := Runner{Logger: &testLogger{}}
	cfg := RunConfig{
		WorkDir:      dir,
		RalphDir:     dir,
		Prompt:       "test",
		RawLog:       rawLog,
		PollInterval: 50 * time.Millisecond,
		Timeouts:     Timeouts{Idle: 300 * time.Millisecond},
	}

	event := `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","structured_output":null}`
	result := runWithCommand(t, &runner, cfg, "sh", "-c", `printf '%s\n' "$0"; sleep 5`, event)

	if !result.IdleTimeout {
		t.Fatalf("expected the idle timeout to end the run, got %+v", result)
	}
	if result.Completed {
		t.Error("a result without structured output must not report Completed")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
