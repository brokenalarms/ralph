# Claude-native agent lifecycle

Ralph wraps Claude Code. Several lifecycle mechanisms in Ralph were built
before Claude Code offered native equivalents; they now duplicate the CLI,
add failure modes (kill races, string scraping), and discard context the
CLI would otherwise keep. This spec moves the agent lifecycle onto the
CLI's native primitives so Ralph keeps only what it uniquely owns: the
task backlog, dependency gating, the git/PR/merge pipeline, and an
independent verifier.

Governing architecture: `docs/specs/architecture.md` (Principle 7 — typed
outcomes across module boundaries; agent-output parsing stays in
`internal/claude` / `internal/agent`).

## Verified CLI behavior (claude 2.1.311)

Each claim below was exercised against the installed CLI, not inferred.

1. **Structured completion.** `--json-schema <schema>` with
   `--output-format stream-json` ends the stream with one
   `{"type":"result", ...}` event carrying `subtype` (`"success"`),
   `is_error`, `session_id`, `terminal_reason` and `structured_output`
   (the schema-conforming object). The agent finishes its turn and the
   process exits on its own — nothing needs to kill it.
2. **Resume keeps the session.** `--resume <session_id> -p <message>` in
   print mode continues the same session with full prior context (the
   resumed agent recalled the file content it wrote in the first run) and
   reports the same `session_id`. `--json-schema` applies to the resumed
   turn too.
3. **Context window.** The result event's `modelUsage.<model>.contextWindow`
   reports `1000000` for current models (including haiku). Ralph's
   "200K" wording predates this.
4. **Stop hooks** passed via `--settings` block the agent from finishing
   (exit code 2, stderr fed back to the agent). Not adopted — see
   "Decided against".
5. **A killed session still emits a result event.** SIGTERM mid-turn ends
   the stream with `{"type":"result","subtype":"success","is_error":false,
   "terminal_reason":"completed","structured_output":null}`. `subtype:
   "success"` alone therefore proves nothing; only a non-null, schema-valid
   `structured_output` is a completion.
6. **A killed session is resumable.** `--resume <session_id>` on a session
   killed mid-turn continues it with full prior context. Every stream event,
   including the first (`{"type":"system","subtype":"init",...}`), carries
   `session_id`, so the ID is known even when no completion is produced.
7. **Resuming an unknown session fails fast and typed.** Exit code 1 with a
   final `{"type":"result","subtype":"error_during_execution",
   "is_error":true,"num_turns":0,...}`.
8. **Spend cap.** Exceeding `--max-budget-usd` ends the run with exit code 1
   and `{"type":"result","subtype":"error_max_budget_usd","is_error":true,
   "terminal_reason":"budget_exhausted","structured_output":null}`.
9. **Structured output needs no tool permission.** A `--json-schema` query
   with `--allowedTools Read,Grep,Glob` still returns `structured_output`
   with no permission denials.

## Target design

### Completion is a structured result, not a signal file

The iteration agent and every fix agent run with `--json-schema` and a
completion schema:

```json
{"type":"object",
 "properties":{
   "outcome":{"type":"string","enum":["changed","no_code_needed"]},
   "summary":{"type":"string"}},
 "required":["outcome","summary"]}
```

The agent finishes its turn normally. When the process exits,
`claude.Runner` reads the final `result` event from the raw log and maps it
to a typed `claude.Result`: `outcome == "changed"` → `SignalDetected`,
`outcome == "no_code_needed"` → `SignalDetected` + `NoCodeNeeded`, and
`Summary` and `SessionID` populated from the event. A run that exits
without a `result` event carrying a valid `structured_output` is a run with
no completion — never a success.

Verification (`RunConfig.OnSignal`) runs **after** the process exits, on
the structured result. There is no kill-on-signal path and no "signal
rejected, agent continues" path: once the agent has ended its turn it is
gone, and further work happens through a resumed session (next section).

Removed: the `.signal_complete`, `.signal_no_code_needed`,
`.signal_all_complete` and `.signal_current_task` files, their prompt
tokens (`{{SIGNAL_TOKEN}}`, `{{NO_CODE_NEEDED_TOKEN}}`,
`{{ALL_COMPLETE_TOKEN}}`, `{{CURRENT_TASK_TOKEN}}`, `{{SIGNAL_COMPLETE}}`),
and `waitForOutputSettle`. `AllComplete` is vestigial (Ralph assigns one
task per iteration; nothing branches on it) and `current_task` duplicates
what Ralph already knows (it assigned the task).

Kept: the `feedback` and `stop` files. Those are user commands, not
agent↔orchestrator completion signals, and still kill/stop the run.

### Verifier verdict is structured and fails closed

The LLM verifier query runs with `--output-format json` and a verdict schema
(`{"verdict":"approve"|"reject","reason":string}`). The envelope is decoded
in `internal/agent`; a query error, an error envelope, or an undecodable
verdict is an **inconclusive** result, which the loop treats as an
infrastructure abort (no attempt consumed, no fix agent, nothing shipped) —
never as a pass.

### Fix loops resume the iteration session

Within the verify pipeline (tests → compile → LLM verify, all before ship),
the **first** fix attempt of each fix plan resumes the iteration agent's own
session (`--resume <session_id>`, the iteration's model) with a short
feedback message, so the agent corrects its own work with its full context.
Later attempts, and a resume that fails (finding 7), use the existing cold
fix agent on the configured fix model — an independent second look.
Post-ship fix agents (CI, review comments, conflict resolution) stay cold.

### An interrupted iteration resumes its session

When ralph itself interrupts a healthy iteration — user feedback
(`FeedbackKill`) or a usage limit (`RateLimited`) — the next attempt on the
same task resumes the killed session (finding 6) instead of cold-starting
with attempt history. The session ID is held in memory for the current task
only. Idle/wall-clock timeouts, context-window overflow, and runs that exit
without a completion still cold-start: their session is suspect. A failed
resume falls back to a cold start without consuming an attempt.

### Spend cap is a typed outcome

`max_budget_usd` (opt-in) is passed as `--max-budget-usd`. A run that ends
with `error_max_budget_usd` is a typed `BudgetExhausted` result; the loop
skips the task with skip reason `budget_exhausted` rather than retrying a
run that would deterministically hit the same cap.

### Context window wording

Logs and comments stop asserting a 200K window. Behavior is unchanged: auto-
compaction stays disabled, and exceeding the model's window
("Prompt is too long") is still treated as "task too big". With a 1M window
that is a far rarer and far more expensive event, which is why the opt-in
spend cap (`max_budget_usd`) matters.

## Enforcement invariants

- No Go file reads or writes `.signal_complete`, `.signal_no_code_needed`,
  `.signal_all_complete` or `.signal_current_task`.
- No prompt template instructs the agent to `echo` into a signal path.
- `structured_output` is decoded only in `internal/claude` (iteration/fix
  agents) and `internal/agent` (verifier queries).
- An agent run with no decodable structured result never reaches ship or
  close.

## Decided against

- **Stop hook running the test suite.** It would make the agent self-correct
  before finishing, but resuming the session on a test failure gives the
  same in-context self-correction under Ralph's control, without shipping
  a hook script into every target project or running the suite twice.

## Remaining work

Every item is tracked by a bead; nothing here is un-beaded.

- Completion is a structured result; context-window wording — ralph-r2fz.
- Verifier verdict is structured and fails closed — ralph-9pbi.
- Spend cap pass-through (`max_budget_usd`, `fallback_model`) — ralph-116z.
- Spend cap is a typed outcome — ralph-2qc7.
- Fix loops resume the iteration session — ralph-i9oj.
- An interrupted iteration resumes its session — ralph-sne0.
- Move this spec to `docs/specs/done/` — ralph-k3wg.
