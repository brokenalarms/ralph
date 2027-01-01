package claude

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/brokenalarms/ralph/internal/logging"
)

// Outcome is the agent's declared result for its task, returned through
// Claude Code's structured output (--json-schema) when the agent ends its turn.
type Outcome string

const (
	OutcomeChanged      Outcome = "changed"
	OutcomeNoCodeNeeded Outcome = "no_code_needed"
)

// CompletionSchema is the --json-schema every agent run is given. The CLI
// enforces it, so a decoded structured_output always names one of the
// Outcome values and a summary.
const CompletionSchema = `{"type":"object","properties":{"outcome":{"type":"string","enum":["changed","no_code_needed"]},"summary":{"type":"string"}},"required":["outcome","summary"],"additionalProperties":false}`

// SimulatorCompletionSchema is CompletionSchema with a required simulator
// report, given to the iteration agent of a project that has an iOS Simulator.
const SimulatorCompletionSchema = `{"type":"object","properties":{"outcome":{"type":"string","enum":["changed","no_code_needed"]},"summary":{"type":"string"},"simulator":{"type":"object","properties":{"seen":{"type":"array","items":{"type":"object","properties":{"what":{"type":"string"},"screenshot":{"type":"string"}},"required":["what","screenshot"],"additionalProperties":false}},"tested_only":{"type":"array","items":{"type":"string"}},"untried":{"type":"array","items":{"type":"string"}}},"required":["seen","tested_only","untried"],"additionalProperties":false}},"required":["outcome","summary","simulator"],"additionalProperties":false}`

// SimulatorReport is an agent's account of how far it checked its change in
// the iOS Simulator.
type SimulatorReport struct {
	Seen       []SimulatorSighting `json:"seen"`
	TestedOnly []string            `json:"tested_only"`
	Untried    []string            `json:"untried"`
}

// SimulatorSighting is one change the agent watched happen in the simulator,
// with the path of the screenshot it took at that moment.
type SimulatorSighting struct {
	What       string `json:"what"`
	Screenshot string `json:"screenshot"`
}

// Empty reports whether the report says nothing at all.
func (r *SimulatorReport) Empty() bool {
	return r == nil || len(r.Seen)+len(r.TestedOnly)+len(r.Untried) == 0
}

// subtypeBudgetExhausted is the result-event subtype the CLI emits when a run
// stops because it spent its --max-budget-usd cap.
const subtypeBudgetExhausted = "error_max_budget_usd"

// Completion is the structured result an agent returned when it ended its
// turn, with the session that produced it.
type Completion struct {
	Outcome   Outcome
	Summary   string
	SessionID string
	// Simulator is nil unless the run was given SimulatorCompletionSchema.
	Simulator *SimulatorReport
}

// runEnd is the decoded result of an agent run: the Completion
// when the agent finished its turn, or the typed reason it did not.
type runEnd struct {
	Completion
	BudgetExhausted bool
	// NoTurnsRun marks an error result reported before the model ran a single
	// turn — the CLI's response to --resume with a session it cannot find.
	NoTurnsRun bool
}

type resultEvent struct {
	Type             string           `json:"type"`
	Subtype          string           `json:"subtype"`
	IsError          bool             `json:"is_error"`
	SessionID        string           `json:"session_id"`
	NumTurns         *int             `json:"num_turns"`
	StructuredOutput *structuredReply `json:"structured_output"`
}

type structuredReply struct {
	Outcome   Outcome          `json:"outcome"`
	Summary   string           `json:"summary"`
	Simulator *SimulatorReport `json:"simulator"`
}

// decodeResultEvent decodes one raw-log line as a stream-json result event.
// ok is false for any other line.
func decodeResultEvent(line []byte) (resultEvent, bool) {
	var ev resultEvent
	if len(line) == 0 || line[0] != '{' {
		return ev, false
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "result" {
		return ev, false
	}
	return ev, true
}

// completion returns the agent's structured completion carried by the event.
// ok is false when the result reports an error, or the structured output is
// missing or names an unknown outcome — the agent did not complete.
func (ev resultEvent) completion() (Completion, bool) {
	if ev.IsError || ev.Subtype != "success" || ev.StructuredOutput == nil {
		return Completion{}, false
	}
	switch ev.StructuredOutput.Outcome {
	case OutcomeChanged, OutcomeNoCodeNeeded:
	default:
		return Completion{}, false
	}
	return Completion{
		Outcome:   ev.StructuredOutput.Outcome,
		Summary:   strings.TrimSpace(ev.StructuredOutput.Summary),
		SessionID: ev.SessionID,
		Simulator: ev.StructuredOutput.Simulator,
	}, true
}

// parseCompletion returns the first structured completion in a run's raw
// stream-json output. ralph stops the agent as soon as it delivers one, and
// a stopped session can append a later result event without structured
// output, so the first completion is the agent's answer. Without any
// completion ok is false and the last result event classifies the run: a run
// stopped by its spend cap is flagged BudgetExhausted; an error result that
// ran zero turns is flagged NoTurnsRun.
func parseCompletion(runLog string) (runEnd, bool) {
	var last *resultEvent
	scanner := bufio.NewScanner(strings.NewReader(runLog))
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		ev, ok := decodeResultEvent(scanner.Bytes())
		if !ok {
			continue
		}
		if c, ok := ev.completion(); ok {
			return runEnd{Completion: c}, true
		}
		last = &ev
	}
	if last != nil && last.Subtype == subtypeBudgetExhausted {
		return runEnd{BudgetExhausted: true, Completion: Completion{SessionID: last.SessionID}}, false
	}
	if last != nil && last.IsError && last.NumTurns != nil && *last.NumTurns == 0 {
		return runEnd{NoTurnsRun: true}, false
	}
	return runEnd{}, false
}

// firstSessionID returns the session ID of the first stream event in a run's
// raw log that carries one. Every stream-json event names its session, so
// this identifies the session of a run that never reached a result event.
func firstSessionID(runLog string) string {
	scanner := bufio.NewScanner(strings.NewReader(runLog))
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(line, &ev) == nil && ev.SessionID != "" {
			return ev.SessionID
		}
	}
	return ""
}

// Killed reports whether ralph terminated the run before the agent could
// finish its turn, in which case any result event is not a completion.
func (r Result) Killed() bool {
	return r.IdleTimeout || r.WallClockTimeout || r.RateLimited || r.Compacted
}

// readCompletion decodes the run's structured completion from the raw log
// and, for an OutcomeChanged completion, runs OnComplete verification.
func (r *Runner) readCompletion(cfg RunConfig, runLogStart int64, result Result) Result {
	runLog, err := readLogFrom(cfg.RawLog, runLogStart)
	if err != nil {
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Reading raw log for completion failed: %v", err)
		return result
	}
	end, ok := parseCompletion(runLog)
	if end.BudgetExhausted {
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Claude stopped: spend cap (--max-budget-usd) exhausted")
		result.BudgetExhausted = true
		result.SessionID = end.SessionID
		return result
	}
	if end.NoTurnsRun && cfg.ResumeSessionID != "" {
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Claude could not resume session %s", cfg.ResumeSessionID)
		result.ResumeFailed = true
		return result
	}
	if !ok {
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Model: cfg.Model}, "Claude exited (no structured completion)")
		return result
	}
	c := end.Completion
	if c.Summary == "" {
		c.Summary = "task done"
	}
	result.SessionID = c.SessionID
	result.Summary = c.Summary
	result.Simulator = c.Simulator
	r.logCompletion(cfg, c.Outcome, c.Summary)

	if c.Outcome == OutcomeNoCodeNeeded {
		result.Completed = true
		result.NoCodeNeeded = true
		return result
	}
	if cfg.OnComplete == nil {
		result.Completed = true
		return result
	}

	result.OnCompleteUsed = true
	outcome := r.runOnCompleteWithFeedbackWatch(cfg, c)
	if outcome == completionRejected && cfg.Ctx != nil && cfg.Ctx.Err() != nil {
		outcome = completionInterrupted
	}
	switch outcome {
	case completionAccepted:
		result.Completed = true
	case completionRejected:
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Verification rejected completion")
		result.VerificationFailed = true
	case completionInterrupted:
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Interrupted — completion not verified")
		result.Interrupted = true
	case feedbackInterrupt:
		result.FeedbackKill = true
	}
	return result
}

func (r *Runner) logCompletion(cfg RunConfig, outcome Outcome, summary string) {
	opts := logging.Opts{Domain: logging.LLM, Level: logging.Success, Model: cfg.Model}
	if cfg.TaskID != "" {
		r.Logger.Emit(opts, "%s %s: %s", cfg.TaskID, outcome, summary)
		return
	}
	r.Logger.Emit(opts, "%s: %s", outcome, summary)
}

type onCompleteOutcome int

const (
	completionAccepted onCompleteOutcome = iota
	completionRejected
	completionInterrupted
	feedbackInterrupt
)

// runOnCompleteWithFeedbackWatch runs OnComplete while polling for the user
// feedback file. Feedback arriving during verification (tests, LLM review,
// fix agents) takes priority: the run is reported as a feedback restart.
func (r *Runner) runOnCompleteWithFeedbackWatch(cfg RunConfig, c Completion) onCompleteOutcome {
	verdict := func(accepted bool) onCompleteOutcome {
		if accepted {
			return completionAccepted
		}
		return completionRejected
	}
	if cfg.FeedbackFile == "" {
		return verdict(cfg.OnComplete(c))
	}

	done := make(chan bool, 1)
	go func() {
		done <- cfg.OnComplete(c)
	}()

	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case accepted := <-done:
			return verdict(accepted)
		case <-ticker.C:
			if _, err := os.Stat(cfg.FeedbackFile); err == nil {
				os.Remove(cfg.FeedbackFile)
				r.Logger.Emit(logging.Opts{Domain: logging.LLM, Model: cfg.Model}, "Feedback signal detected — restarting agent")
				return feedbackInterrupt
			}
		}
	}
}
