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

// subtypeBudgetExhausted is the result-event subtype the CLI emits when a run
// stops because it spent its --max-budget-usd cap.
const subtypeBudgetExhausted = "error_max_budget_usd"

// completion is the decoded final result event of an agent run.
type completion struct {
	Outcome         Outcome
	Summary         string
	SessionID       string
	BudgetExhausted bool
}

type resultEvent struct {
	Type             string           `json:"type"`
	Subtype          string           `json:"subtype"`
	IsError          bool             `json:"is_error"`
	SessionID        string           `json:"session_id"`
	StructuredOutput *structuredReply `json:"structured_output"`
}

type structuredReply struct {
	Outcome Outcome `json:"outcome"`
	Summary string  `json:"summary"`
}

// parseCompletion finds the last result event in a run's raw stream-json
// output and returns the agent's structured completion. ok is false when the
// run produced no result event, the result reports an error, or the
// structured output is missing or names an unknown outcome — all of which
// mean the agent did not complete. A run stopped by its spend cap is not ok
// and is flagged BudgetExhausted.
func parseCompletion(runLog string) (completion, bool) {
	var last *resultEvent
	scanner := bufio.NewScanner(strings.NewReader(runLog))
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev resultEvent
		if json.Unmarshal(line, &ev) != nil || ev.Type != "result" {
			continue
		}
		last = &ev
	}
	if last != nil && last.Subtype == subtypeBudgetExhausted {
		return completion{BudgetExhausted: true, SessionID: last.SessionID}, false
	}
	if last == nil || last.IsError || last.Subtype != "success" || last.StructuredOutput == nil {
		return completion{}, false
	}
	switch last.StructuredOutput.Outcome {
	case OutcomeChanged, OutcomeNoCodeNeeded:
	default:
		return completion{}, false
	}
	return completion{
		Outcome:   last.StructuredOutput.Outcome,
		Summary:   strings.TrimSpace(last.StructuredOutput.Summary),
		SessionID: last.SessionID,
	}, true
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
	c, ok := parseCompletion(runLog)
	if c.BudgetExhausted {
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Claude stopped: spend cap (--max-budget-usd) exhausted")
		result.BudgetExhausted = true
		result.SessionID = c.SessionID
		return result
	}
	if !ok {
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Model: cfg.Model}, "Claude exited (no structured completion)")
		return result
	}
	result.SessionID = c.SessionID
	result.Summary = c.Summary
	if result.Summary == "" {
		result.Summary = "task done"
	}
	r.logCompletion(cfg, c.Outcome, result.Summary)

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
	switch r.runOnCompleteWithFeedbackWatch(cfg, result.Summary) {
	case completionAccepted:
		result.Completed = true
	case completionRejected:
		r.Logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cfg.Model}, "Verification rejected completion")
		result.VerificationFailed = true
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
	feedbackInterrupt
)

// runOnCompleteWithFeedbackWatch runs OnComplete while polling for the user
// feedback file. Feedback arriving during verification (tests, LLM review,
// fix agents) takes priority: the run is reported as a feedback restart.
func (r *Runner) runOnCompleteWithFeedbackWatch(cfg RunConfig, summary string) onCompleteOutcome {
	verdict := func(accepted bool) onCompleteOutcome {
		if accepted {
			return completionAccepted
		}
		return completionRejected
	}
	if cfg.FeedbackFile == "" {
		return verdict(cfg.OnComplete(summary))
	}

	done := make(chan bool, 1)
	go func() {
		done <- cfg.OnComplete(summary)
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
