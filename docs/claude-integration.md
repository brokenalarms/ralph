# Claude Code integration — record and refresh procedure

Ralph wraps the Claude Code CLI. This file records what ralph relies on from
the CLI, what ralph deliberately still does itself, and how to bring ralph
back in line when the CLI or the models move on. It is a living record: update
it whenever the integration changes.

**Guiding rule:** ralph owns what Claude Code has no equivalent for — the task
backlog, dependency gating, the git/PR/merge pipeline, and an independent
verifier. Everything about running an agent (finishing, resuming, limits,
effort, model fallback) should use the CLI's own mechanism when one exists.
A hand-built mechanism that duplicates the CLI is a defect to remove, not a
feature to maintain.

## Last refresh

| | |
|---|---|
| Date | 2026-12-05 |
| CLI version verified against | claude 2.1.311 |
| Models at the time | Fable 5.2, Opus 5.5, Sonnet, Haiku 5.5 (context window reported: 1,000,000 tokens) |
| Design spec | `docs/specs/done/claude-native-lifecycle.md` |
| Tracking | beads labelled `claude-integration` |

## CLI behaviors ralph relies on

Each row is a behavior ralph's code depends on. If a probe stops producing the
stated result, the code that depends on it is at risk. Probes cost a few cents
on haiku; run them from an empty scratch directory with `< /dev/null`.

`SCHEMA` below is
`{"type":"object","properties":{"outcome":{"type":"string","enum":["changed","no_code_needed"]},"summary":{"type":"string"}},"required":["outcome","summary"]}`.

| # | Behavior | Probe | Expected | Depended on by |
|---|---|---|---|---|
| 1 | Structured completion in stream mode | `claude --print --verbose --output-format stream-json --permission-mode bypassPermissions --json-schema "$SCHEMA" --model haiku -p 'Create hello.txt containing hi, then finish.'` | A `{"type":"result","subtype":"success","is_error":false,"structured_output":{...}}` line. While a background task the agent started is still running, the process does not exit after this result event; it runs a further turn when that task finishes. ralph therefore stops the process and its descendants on the first structured completion | `internal/claude` poll and completion reader |
| 2 | The completion tool is named `StructuredOutput` | grep the probe-1 output for `"name":"StructuredOutput"` | One `tool_use` with that name | stream log `[signal]` line |
| 3 | Structured output in JSON mode, with a restricted allowlist | `claude --print --output-format json --allowedTools Read,Grep,Glob --json-schema '<verdict schema>' --model haiku -p 'Is 2+2=4? approve if true.'` | One JSON object with `structured_output` and empty `permission_denials` | verifier query (`agent.Runner.Query`) |
| 4 | Every stream event carries `session_id` | first line of probe-1 output | `{"type":"system","subtype":"init",...,"session_id":"..."}` | session resume |
| 5 | `--resume` keeps full context | re-run probe 1 with `--resume <session_id> -p 'What did you write into hello.txt?'` | Same `session_id`; answer recalls the earlier turn; new `structured_output` | fix-loop resume, interrupted-iteration resume |
| 6 | A killed session reports "success" with no structured output | start probe 1 with a prompt that runs `sleep 60`, SIGTERM it mid-turn | Last line `{"type":"result","subtype":"success",...,"structured_output":null}` | why `subtype` alone is never trusted as completion |
| 7 | A killed session is resumable | `--resume` the session from probe 6 | Continues with prior context and completes | interrupted-iteration resume |
| 8 | Resuming an unknown session fails typed | `--resume 11111111-2222-4333-8444-555555555555 ...` | Exit 1; `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0}` | cold-start fallback |
| 9 | Spend cap fails typed | probe 3 with `--max-budget-usd 0.0001` | Exit 1; `{"type":"result","subtype":"error_max_budget_usd","is_error":true,"terminal_reason":"budget_exhausted"}` | `budget_exhausted` skip |
| 10 | Context window size | `jq '.modelUsage' ` on a probe-3 result | `contextWindow` per model | "task too big" handling; bead sizing guidance |
| 11 | Flags exist | `claude --help` | `--json-schema`, `--resume`, `--effort <low\|medium\|high\|xhigh\|max>`, `--max-budget-usd`, `--fallback-model`, `--setting-sources` | argument construction in `internal/claude`, `internal/agent` |
| 12 | `disableAllHooks` stops hooks but keeps project instructions | in a scratch project whose `.claude/settings.json` has a SessionStart hook (e.g. `bd prime --hook-json`) and whose CLAUDE.md holds a marker word: `claude --print --setting-sources project --settings '{"disableAllHooks":true}' --model haiku -p 'Quote any marker word from CLAUDE.md and any SessionStart hook output.'` | The hook does not run; CLAUDE.md is still loaded (verified on claude 2.1.311) | `--settings` on iteration/fix runs (`internal/claude`) and verifier queries (`agent.Runner.Query`) |

## What ralph still does itself, on purpose

Do not "modernize" these away without a reason recorded here.

- **Beads backlog, release gate, dependency graph.** No CLI equivalent.
- **Git, PR, CI and stack-merge pipeline.** Ralph's core value; agents never
  push or merge.
- **Independent LLM verifier.** A separate process judging the diff against
  the acceptance criteria, and searching the project for existing code the
  diff repeats. The working agent does not grade itself.
- **Cold fix agent on later fix attempts.** The first fix attempt resumes the
  agent that wrote the code; later attempts get an independent second look.
- **Hermetic agent context.** `--setting-sources project`, all hooks
  disabled, auto-memory off: runs must be reproducible across machines.
  Interactive task-manager and review sessions keep project hooks.
- **Auto-compaction disabled** (`DISABLE_AUTO_COMPACT=1`). Overflowing the
  window is treated as "task too big" rather than silently summarized.
- **Idle and wall-clock watchdogs, rate-limit wait.** The spend cap and model
  fallback complement them; they do not replace detecting a hung process.
- **`feedback` and `stop` files.** User commands, not agent signalling.
- **The iOS Simulator, for projects that set the `ios_*` config keys.** The
  Claude desktop app's simulator tools are not available to a headless run,
  so ralph starts one simulator per project itself and agents drive it with
  `ralph sim`, which wraps `xcrun simctl` and `idb`. The session reaches
  every child process through the environment (`RALPH_SIMULATOR_UDID` and
  the `RALPH_IOS_*` variables), and the instructions reach only the
  iteration agent, through `prompts/ios-simulator.md`.
- **The simulator report, on those same projects.** The iteration agent is
  given a stricter `--json-schema` (`claude.SimulatorCompletionSchema`) whose
  required `simulator` object lists what it watched in the simulator, each
  with a screenshot, what it only tested, and what nobody tried. The CLI
  enforces the shape; ralph checks the content, because a schema cannot say
  that a screenshot file exists. An incomplete report resumes the iteration
  session once with what is missing. The screenshots are pushed to the orphan
  branch `ralph/evidence` and linked from the pull request, since GitHub has
  no API for attaching an image to one, and the local copies are deleted.
  Fix agents and other projects keep `claude.CompletionSchema`.

## Considered and declined

- **Stop hook that runs the test suite.** It works (exit code 2 blocks the
  agent from finishing), but resuming the session on a test failure gives the
  same in-context self-correction under ralph's control, without installing a
  hook into every target project or running the suite twice.
- **Replacing the loop with native background, cloud or workflow sessions.**
  They do not provide the beads backlog or the merge pipeline.
- **Resuming after idle timeout, wall-clock timeout, context overflow or a
  crash.** Those sessions are suspect; they cold-start.

## Decisions made in this refresh

Nothing is left open; each decision below is implemented by the bead named.

- **Verifier default models: haiku, then sonnet.** The verifier runs on
  every bead, so its first-attempt model is on the critical path of every
  iteration; a sonnet/opus first pass made every verification slower.
  Escalation gives a stronger second opinion when haiku rejects. Overridable
  in `.ralph/config.toml`. — ralph-tfnk
- **Whatever the verifier notices goes back to the agent, never to the log
  alone.** A diff that ignores the bead's Reuse section, or breaks a rule its
  governing spec or the project's CLAUDE.md states, is refused: the acceptance
  criteria are the floor, not the whole review. Nits, existing problems in
  touched code, and judgement calls on reuse or fit get `revise`, which sends
  the work back once and then lets it pass, since the fix loop makes them
  cheap to act on before merge. Problems outside the diff's reach are left to
  the audit; the verifier files nothing for later.
- **Bead sizing no longer rests on context compaction.** With a
  1,000,000-token window, overflow is rarely the limit. Every bead pays a
  fixed cost (cold agent context, verifier pass, PR, CI, merge), so edits to
  the same files serving one goal are grouped into one bead; the upper bound
  is what one verifier pass can check against every criterion, and beads split
  only along real seams. — ralph-ipt3
- **Splitting and creating owned beads never need permission; the release
  gate is the only confirmation.** The prompt said both "split at your own
  discretion" and "always get user confirmation first"; the first wins.
  — ralph-ipt3
- **The iteration agent runs scoped tests; the orchestrator runs the full
  suite.** The prompt said both to run the full suite and not to.
  — ralph-w83v
- **Prompt rules are stated once, in plain wording.** Current models follow
  instructions literally and over-apply shouted or repeated rules.
  Iteration prompts — ralph-w83v. Task-manager release-gate, ownership and
  self-work rules — ralph-5u4p. Small stale references — ralph-e0ho.
- **The iteration agent no longer receives bead-creation guidance.** All 633
  lines of `bead-creation.md` were appended to every iteration prompt, left
  over from when iteration agents could run `bd`. — ralph-4ppi

- **ralph defers to `bd prime` for bd's command reference.** `bd init`
  installs bd's guidance into every project (a CLAUDE.md / AGENTS.md block and
  a SessionStart hook running `bd prime --hook-json`), so a parallel copy in
  ralph's prompts only went stale. The task-manager prompt keeps only ralph's
  own bd conventions and says ralph's rules win where they differ.
  Non-interactive agents run with hooks disabled and are told to ignore the
  Beads block, since the orchestrator owns every bd operation. — ralph-2n7p

## Refresh procedure

Run this in a `ralph task` session when a new Claude Code release or model
generation lands, or when agent behavior drifts. Ask for: "refresh the Claude
integration per docs/claude-integration.md".

1. **Record the new baseline.** `claude --version`; note current model names.
2. **Re-run the probes** in the table above. Any probe whose result changed is
   a finding: name the depending code and decide fix-or-adapt before anything
   else, because that code is already at risk.
3. **Check what each agent is actually sent.** Read the assembly functions
   in `internal/prompt` and confirm every template an agent receives is one
   it can act on. Look for rules stated more than once, rules that contradict
   each other, and guidance for tools the agent is blocked from using.
4. **Look for new native features.** Diff `claude --help` against row 11 and
   read the release notes. For each new flag or behavior, ask: does ralph
   hand-build this today? Check the "still does itself" list first — if the
   mechanism is there, the reason it was kept is recorded.
5. **Look for stale assumptions.** Grep the Go code and prompts for hardcoded
   model names, window sizes, token counts, and timing constants that encode a
   model-era limit.
6. **Test before proposing.** Exercise every candidate against the real CLI
   and quote the actual output. Local green is not proof: the runner's timing
   bugs in the 2026-12 refresh passed locally and failed on CI.
7. **Sort the work.** Changes to how the loop runs or finishes its own agents
   are hands-on (a broken loop cannot repair itself) and land one at a time
   with the loop idle. Bounded, testable changes become beads, with the CLI
   evidence quoted verbatim in the description.
8. **Leave no open decisions.** Decide each question, record the decision
   and its reason here, and put the work in the backlog.
9. **Update this file** — the "Last refresh" table, the probe table, and the
   lists — in the same PR as the first change.

## History

- **2026-12-05** — First record. Completion moved from signal files to
  structured output (PR #875). Follow-up beads: structured verifier verdict,
  spend cap and fallback model, typed budget exhaustion, per-bead effort,
  fix-loop session resume, interrupted-iteration resume, startup checks moved
  from the task-manager prompt into Go, verifier defaults kept at haiku then sonnet, prompt
  rules consolidated, bead-creation guidance removed from the iteration
  prompt.
