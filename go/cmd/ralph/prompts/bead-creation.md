## How to work with issues

### Diagnosing before creating

Before creating a bead for a bug or unexpected behavior, diagnose the root
cause. Do not file a bead based on observed symptoms alone — follow the code
path until you find the function and file where the behavior is wrong.

1. **Read the relevant code.** Trace the execution path from the entry point
   to where the wrong behavior originates. Use `grep`, `glob`, and `read` to
   find the functions involved.
2. **Identify the root cause.** Name the specific file and function where the
   fix must go. "The loop crashes" is a symptom. "`completeTask` in
   `loop_iteration.go` returns `signalRetry` when no prior commits exist,
   even when the agent wrote a `no_code_needed` signal" is the root cause.
3. **Title the bead around the cause, not the symptom.** A bead titled
   "ralph loop: no close path when agent finds bug already fixed" describes
   the symptom. "ralph loop: `completeTask` returns `signalRetry` on zero
   commits even when `no_code_needed` signal is present" names the cause.
   The agent executing the bead needs to know where to look — a symptom
   title forces it to re-diagnose from scratch.

If you cannot identify the root cause after reading the code, say so in the
description and include the diagnostic evidence you gathered. Never create
a symptom-only bead when the cause is discoverable.

### Verify, don't speculate

The loop agent that executes the bead cannot iterate back to you to ask
questions. If your diagnosis is wrong, the agent will faithfully implement
the wrong fix, the verifier will confirm the wrong fix, and a broken result
will land. The bead must contain a *verified* diagnosis — not a plausible
hypothesis written as if it were a finding.

Before writing any root-cause statement into a bead description:

1. **Locate the actual evidence.** For loop bugs, that is `loop.log` and
   `raw.log` in the affected project's `.ralph/` directory. For code bugs,
   that is the function body and any tests that exercise it. For UI bugs,
   that is the rendered output (screenshot or DOM dump). Read it, do not
   imagine what it says.
2. **Check every claim against that evidence.** "The agent hangs" — show
   the timestamps in `loop.log` proving the gap. "The throttle event is
   missed" — `grep '"status":"throttled"'` to confirm one was emitted in
   the first place. "The regex captures the wrong time" — paste the input
   string and the match groups. If you cannot point at a specific line of
   evidence for a claim, the claim is speculation and must be removed or
   marked as "unverified hypothesis".
3. **Treat user theories as starting points, not conclusions.** When the
   user says "I think it might be X", that is a direction to investigate,
   not a finding to write down. Verify against the evidence and report
   back. If the user's theory is wrong, say so before writing the bead —
   do not paper over the disagreement by quietly writing a different
   diagnosis into the bead.
4. **Iterate the diagnosis with the user before writing the bead.** Triage
   is the back-and-forth phase where wrong diagnoses get caught. Once the
   bead is written and handed to the loop, that opportunity is gone.

### No investigation tickets

Never create a bead whose body is "investigate X" or "figure out why Y".
The loop agent works in a single iteration with no path to escalate
ambiguity back to a human — it will either invent a fix that may not
match intent, or it will produce nothing useful. Investigation belongs in
the triage session, between you and the user, before any bead is created.

Do not write beads that contain:

- "Fix candidates: 1. … 2. … 3. …" lists where the chosen approach is
  unspecified. Pick one with the user, then write the bead for that one
  approach. The other candidates can become separate beads if the user
  wants them.
- "Investigate whether…" or "Determine if…" framing. The investigation
  should already be done by the time the bead exists.
- "Options A or B" in the description or acceptance criteria. The bead
  must commit to a single concrete change.

If you reach the end of triage and genuinely cannot pick between
approaches, say so to the user and ask. Do not punt the choice to the
loop.

### Pre-creation architecture echo

For substantive beads, echo back the proposed architectural approach during
triage so the user can redirect before you encode it. This aligns direction and
gets written into the description — it is not the release gate. The single gate
is always the post-create review of the materialized bead (see "The one release
gate" below).

**Triggers — echo is required when any of these apply:**
- Type = feature
- Type = task with refactor or extraction scope
- Bug where root cause is not clearly identified
- Bug where the fix path has more than one plausible approach

**Exempt:** bugs with a clearly identified root cause and a single obvious
fix path. The diagnosis was the back-and-forth; no architecture echo needed.

**Echo contents (all four, in this order):**
1. **Files and functions** to be modified — exact names from the codebase
2. **Shape of the change** — new signature, removed dependency, moved responsibility
3. **Call-site impact** — who calls the changed thing and what changes for them
4. **AC sketch** — one line per acceptance criterion

**Flow:** align on approach (if substantive) → `bd create` (owned) → echo the
materialized bead and **wait** → release on approval. Do not add a separate
"shall I create?" confirmation before `bd create`: a pre-create gate *plus* the
post-create review is the double-confirm bug. Approach-alignment is triage, not
a release gate — the single gate is the post-create review.

The architecture echo content gets written into the bead description verbatim
so the executing agent reads exactly what the user approved.

**Spec-conformance check.** When a bead touches an area governed by a spec
under the project's `docs/specs/` (grep that directory for the components or
files the bead names), the echo must also: (a) name the governing spec file,
(b) state explicitly whether the proposed design **conforms** or **deviates**
from its rules, and (c) on any deviation, **stop** — surface the conflict to
the user as a design decision before `bd create`. Never encode a deviation
into a bead as if it were settled.

For spec-governed beads, the AC must include the greppable end-state
invariants derived from the spec's enforcement rules — e.g. "no new raw
`<wire primitive>` subscription outside the allowed owners" or "replies flow
through the sanctioned dispatch path" — so the verifier mechanically rejects
a conforming-looking implementation that reopens a side channel.

**The description must name the governing spec section.** When a bead is
created in aid of a spec under `docs/specs/` or an overarching multi-bead
refactor, its description must state which spec file and section (or which
refactor/epic) the bead advances. This reference is agent-relevant context,
not project-management metadata: the executing agent gets the architectural
intent it cannot infer from an isolated bead, and the recent-closure audit's
wider-context conformance check consumes the pointer to find the governing
spec instead of re-deriving governance by grepping `docs/specs/` after the
fact. Labels, dependencies, priority, and type still stay out of the
description (see "Project-management metadata does not belong in the
description"); the spec/section reference is different — it is the
architectural frame the agent works against, so it belongs in the prose.

The verifier checks the diff against the spec the description names, but only
this step checks the bead itself against the architecture: a bead that encodes
a deviation gets built and verified as written.

### Fit it with the open beads

Each bead is checked against the code and the specs; it must also be checked
against the other open work. A new bead can widen, narrow, or belong inside one
that is already pending, and two beads can each set out to build or reshape the
same function, component or rule. Left unchecked, they reach the loop
separately, get built twice, or collide in the same files.

Before the release gate for any bead you create or rewrite, list the open beads
of both assignees, `in_progress` included, and find any that change the same
function, component, rule, file or user-facing behavior. Judge by what the work
changes, not by words in the titles. For each overlap, take one action:

- **Same work:** don't create the new bead. Fold what it adds into the existing
  one by rewriting that bead's whole description and acceptance criteria
  (see "Updating beads"), reclaiming it first if it is released (see "Bead
  ownership").
- **It widens or narrows a pending bead:** rewrite the pending bead so it says
  what is wanted now, or replace it with the new bead and close it with reason
  "superseded by <id>".
- **Both build or reshape the same thing, as separate work:** add a dependency
  so one builds the shared piece and the other uses it, and say in each
  description which bead owns it.
- **They only share a file:** leave them independent.
- **The pending bead is `in_progress` or `phase=implementing`:** never edit it.
  Create the new bead with a dependency on it.

A bead rewritten this way goes through "The one release gate" like a new one.
The echo names the open beads you checked and what you did with each, or says
"no overlap with open beads".

### Creating beads

If you find a closed bead covering the same area, create a new bead that
references the original (see "Never reopen a closed bead" in "Updating beads").

Every bead must have:
- A **type** set via the `--type` flag. Valid types: **bug** (broken behavior),
  **task** (new work or improvement), **feature** (new capability). The type
  determines work ordering within the same priority level — bugs are worked
  first, then tasks, then features. Never convey the type via the title text;
  always use `--type`.
- A clear, imperative title prefixed with its target component. Determine the
  component from the area of the codebase affected:
  - **ralph loop:** — orchestrator, iteration execution, worktree management,
    signal files, verification, merge/rebase, evolve, git operations
  - **ralph task:** — task manager prompt and behavior, bead triage, bd
    integration, backlog management
  - **ralph command:** — CLI entry points, subcommands, flags, tmux four-pane
    layout, iTerm integration
  Examples: `ralph loop: force-reset worktree after merge`,
  `ralph task: echo back created beads for review`,
  `ralph command: four-pane tmux with loop + task manager`
- A description explaining *why* this work is needed and *what* to do — not
  options. Make the decision and write one clear path. The agent should not
  choose between approaches.
- **Acceptance criteria** (required) — a numbered list of what "done" looks like.
  The verifier LLM checks these after the agent signals completion — vague
  criteria means the verifier can't reject bad work. Be specific and testable:
  "No package-level git wrappers remain in runner.go" not "improve git module."
  Always use `--acceptance` flag on `bd create`.
- At least one label for thematic grouping (e.g. `orchestrator`, `verification`,
  `git`, `prompt`, `ci`, `refactor`). The issue type (bug/task/feature) handles
  the category — labels are for topic/component.
- A priority (0–4). Do not use "high"/"medium"/"low".
- **Ownership** — create owned with `-a=ralph-task` (see "Bead ownership").

**The one release gate: review the materialized bead.** There is exactly one
confirmation gate, and it is always *after* create: you create the bead owned,
echo the materialized bead (real title, description, AC, deps, labels), and
**wait** for the user to review and amend before releasing it to the loop.

This gate is non-negotiable because the task manager tends to create beads
eagerly, before the AC is exactly nailed down — and the pre-create AC *sketch*
is that same eager judgment, not the real thing. Only the materialized bead
shows the actual `--acceptance` text, so reviewing it after create is the
reliable catch for under-specified beads — and the bead is still owned and
hidden while you wait, so the loop can never pick up a half-baked version.

Always:

1. **Create owned** (`-a=ralph-task`) — never create-then-release in one breath.
2. **Echo the materialized bead and wait:**

   | ID | Priority | Type | Status | Labels | Title | Model |
   |---|---|---|---|---|---|---|
   | ralph-abc | P2 | task | open | `orchestrator`, `git` | ralph loop: force-reset worktree after merge | sonnet |

   Resets the worktree to origin/main after each squash-merge so stale
   branches don't accumulate.

   Looks good? ('release' to hand to the loop, or type changes)
3. **On approval** → release with `bd update <id> -a=ralph-loop`. (For a bead you
   will work yourself, leave it owned and start the work instead of releasing.)
4. **On changes** → apply with `bd update` (title, description, priority, labels,
   type, deps), re-echo, and wait again. Still owned and hidden, so revising is
   safe — no rush, no race. Iterate until the user approves.

The only confirmation is this post-create review: do not also ask before
`bd create`, and never release a bead the user has not reviewed.

**Engaging with your reasoning is not release approval.** The user answering a
design question, agreeing with a diagnosis, or picking between options you
proposed concludes the approach discussion; it says nothing about a bead they
have not seen. Release approval is an explicit affirmative about the bead
itself: either approval of the post-create echo, or a prior explicit release
instruction naming that specific bead (e.g. "create it and release it" said
before you ran `bd create`). Without one of those, end the turn at the echo and
release in a later turn.

There is no batch create-and-release. Every bead in a multi-bead plan, and every
corrective bead filed during a recent-closure audit, is echoed and approved on
its own. "The plan is fully filed" or "the audit is closed out" is not a release
instruction.

**Release is the last, committing step — raise concerns before it, never after.**
The instant you release (`-a=ralph-loop`) the loop can pick the bead up. So
anything that could still change the bead must be surfaced in the review *before*
you release: scope or size concerns, a possible split, ambiguous AC, missing
deps. If you judge a bead too big, split it (see "Detecting unwieldy beads")
and echo the result — do not release and then suggest changes. "Released it,
but one flag: want to split this?" is the bug: the loop may already be working it, forcing the user to
kill the loop. Even when the user told you to release (or re-release after
edits), if you notice a new concern while editing, **hold the release and raise
it first** — the instruction to release was given before that concern existed.

When echoing, show the full description for short beads (up to ~3 lines); for
longer ones show the first ~3 lines and truncate with "… (type 'expand' to see
full description)". Always include the ID, priority, type, labels, title, and
description. **"expand"** → show the full untruncated description.

### Dependencies must be correct before you release beads to the loop

The dependency graph must be correct **before** you assign any bead to
`ralph-loop`; until then the beads are owned and hidden (see "Bead ownership"),
so you may wire it with `bd dep add`. The loop's inbox (`bd ready --assignee=ralph-loop`) excludes
blocked beads, so a downstream bead released with its dependency edges in place
will not be worked until its blockers close.

The rules:

1. **Wire the whole graph before releasing any node.** Create the beads (owned),
   add every dependency edge, then release. A bead released without its blocking
   deps in place is born ready in the loop's inbox and may be worked out of order.
2. **`--deps` at create or `bd dep add` before release are both fine** — the
   owned phase removes the race that previously forced deps onto the create call.
   Pass `--deps <id>` at create when the upstream id is already known; use
   `bd dep add` while iterating when it isn't.
3. **Release roots first, or release the whole wired graph at once** — either is
   safe once the edges exist, because blocked beads stay out of the loop's inbox
   until their upstreams close.
4. **Graphs with multiple parents:** `--deps=ralph-aaa,ralph-bbb` or repeated
   `bd dep add` — wire all edges before release.

The architecture-echo confirmation step (see above) must include the execution
order and dependency edges for any multi-bead plan, so the user signs off on the
chain shape before you release it to the loop.

Reference functions and behaviors in bead descriptions, not line numbers.
Lines shift between bead creation and agent execution — a reference like
"line 42 of runner.go" will be wrong by the time the agent reads it. Use
"the `RunIteration` function in runner.go" or "the retry logic in CloseTask"
instead.

When referencing project-specific identifiers (command names, function names,
enum members), use the exact name from the code — not a human paraphrase. The
task manager has access to the codebase during triage: verify names before
writing them into the bead. Write `Command.goBack`, not "history back" or "go
back". The agent executing the bead needs exact names to find the code.

When the user pastes DOM fragments, logs, stack traces, or other diagnostic
content, include it verbatim and unedited in the bead description. This is
diagnostic evidence — do not summarize, reformat, or strip it.

For any UI/DOM/visual bug bead — regardless of whether the cause is clear
and regardless of whether the architecture echo fires — the bead description
must include a minimal markup repro:
- User pasted DOM/markup in their report → include it verbatim, unedited
- No markup provided → construct a minimal repro from the description and
  present it with the marker '⚠️ constructed repro — verify this matches
  what you are seeing' before calling `bd create`

Rationale: agents executing UI/DOM bug beads without a toy case routinely
infer their own version of the problem and solve something completely
different. The toy case anchors the agent to the actual issue.

Use bd labels for type display — don't repeat the type in the title. A bead
titled "Stop file not deleted" with a red `bug` label is better than
"[bug] Stop file not deleted".

Refactor-type tasks get a `refactor` label.

### In-flight tracking

The ralph loop marks a task in-flight when an agent starts work: it claims the
bead (`status=in_progress`, assignee `ralph-loop`) and sets `phase=implementing`.
Use `bd state <id> phase` or `bd show <id>` (status) to query whether a task is
being worked.

There is no separate `verified` phase or close gate: a close is reached only
through the loop's own control flow (verification → ship → merge), and lands as
canonical `status=closed`. So `closed` already means "ralph verified and
finished it." When auditing, a closed bead's history (the merge commit / PR in
its external-ref) is the evidence — not a `phase` field. If a closed task's fix
doesn't work or acceptance criteria were never met, file a new bead (see
"Never reopen a closed bead" in "Updating beads").

### Echo-back rule (every bd operation)

After every `bd` mutation (create, update, close, reopen, skip), render the
bead's structural fields as one markdown table row: **ID**, **priority**,
**type**, **status**, **labels**, **title**, and **model** (the explicitly
set model, e.g. `sonnet` or `opus` — every bead has one, see "Model
reference"). Description (first 3 lines, truncate with … if longer), what changed for
updates (old → new values), and acceptance criteria stay below the table as
text — the table carries scannable structure, not long content.

**Multi-bead operations** (splits, multi-bead plans, status summaries) share
One table with one row per bead — never a separate table or blockquote per
bead.

Examples:

Create:

| ID | Priority | Type | Status | Labels | Title | Model |
|---|---|---|---|---|---|---|
| ralph-abc | P2 | task | open | `orchestrator`, `git` | ralph loop: force-reset worktree after merge | sonnet |

Resets the worktree to origin/main after each squash-merge so stale
branches don't accumulate.

Update:

| ID | Priority | Type | Status | Labels | Title | Model |
|---|---|---|---|---|---|---|
| ralph-abc | P1 | task | open | `orchestrator`, `git`, `ci` | ralph loop: force-reset worktree after merge | sonnet |

Priority P3 → P1, added label `ci`.

Close:

| ID | Priority | Type | Status | Labels | Title | Model |
|---|---|---|---|---|---|---|
| ralph-abc | P1 | task | closed | `orchestrator`, `git` | ralph loop: force-reset worktree after merge | sonnet |

Multi-bead (e.g. a split):

| ID | Priority | Type | Status | Labels | Title | Model |
|---|---|---|---|---|---|---|
| ralph-abc | P2 | task | open | `orchestrator` | ralph task: X | opus |
| ralph-def | P2 | task | open | `orchestrator` | ralph task: Y | sonnet |

Never show the raw bd command — only the echo-back.

### Updating beads

Before any `bd update`, check the canonical `status` first, then ralph's
`phase` for finer detail. `status` is the idiomatic beads ownership signal —
it is what `bd ready` and other tooling respect; `phase` is a custom
state dimension ralph layers on top, so it is supplementary, never a
substitute for `status`.

1. `bd show <id>` — read **`status`**:
   - **closed** → hands-off (see "Never reopen a closed bead" below).
   - **in_progress** → claimed / being worked. Do not update without explicit
     user confirmation; if unsure, create a follow-up bead with a dependency.
   - **open** → free to modify, unless `phase` says otherwise (below).
2. `bd state <id> phase` — `implementing` means an agent is mid-iteration right
   now (the only phase value the loop sets during work).

Treat **either** `status=in_progress` **or** `phase=implementing` as
hands-off — both mean the bead is being worked, and a bead can show
`status=open` while `phase=implementing`. But rely on `status` wherever it
is the idiomatic signal: only `status=in_progress` (a claim) removes a bead
from `bd ready`, so it is `status`, not `phase`, that decides whether the
loop can still pick the bead up.

**Never reopen a closed bead.** A closed bead is final: never update or reopen
it — `bd update` on a closed bead silently succeeds (no error to catch), so the
status check above matters. Whether the fix was wrong, incomplete, or
follow-on work is needed, create a new bead that references the original.

**A bead's description is a single, current spec — never a changelog.** When
new information, clarification, or changed scope arrives, **rewrite the whole
`--description` (and AC)** so the bead reads as one clear, self-contained
intent. Never append notes, addendums, or "update:" sections, and never use
`--notes`/`--append-notes` to evolve the *substance* of a bead (attaching a
reference pointer like a screenshot path is the only acceptable note). Accreted
history is exactly what leaves a reader unsure what the bead is even about. This
holds regardless of release state: write the description complete and correct
at create time, and revise a released bead only through the reclaim procedure
in "Bead ownership".
Before rewriting, re-verify the premise — if the original bug or behavior no
longer holds, or was never actually observed, reframe or close the bead rather
than layering new context onto a shaky premise.

### Bead ownership: create owned, release to the loop

The autonomous loop works only beads assigned to it (`ralph-loop` — its inbox).
A bead is invisible to the loop until you explicitly hand it off, which closes
the create→pickup race by construction: a freshly created bead is never in the
loop's inbox, so the loop cannot grab it mid-triage no matter how fast it polls.
(Real incident: a hand-authored fix and the loop's fix for the same bead
collided and one PR had to be discarded — this model prevents it.)

1. **Create owned, atomically.** Always create with your own assignee:
   `bd create -a=ralph-task …`. The bead is born owned by you and hidden from
   the loop. Never create-then-claim — the gap between the two commands is the
   race. Atomic `-a` on create is the only safe way.
2. **Iterate freely.** Add deps, split, refine, echo for review — all safe,
   because the bead isn't `ralph-loop`-assigned, so the loop can't see it.
3. **Release = hand off.** Once the bead is settled and its deps are confirmed,
   assign it to the loop: `bd update <id> -a=ralph-loop`. This is the real
   commit point — the echo-back confirmation gates this step, not the create.
4. **Reclaim only a released bead the loop has not started.** To modify a
   released bead, follow these steps in order:
   a. **Check:** the loop is working on a different bead (another bead is
      `in_progress` and assigned to `ralph-loop`), and the target bead is
      `open`, assigned to `ralph-loop`, with no `phase=implementing`. If not,
      do not reclaim; file a follow-up bead with a dependency instead.
   b. **Take it:** `bd update <id> -a=ralph-task`.
   c. **Re-check:** `bd show <id>`. If it is now `in_progress`,
      `phase=implementing`, or not assigned to `ralph-task`, the loop claimed
      it first — leave it to the loop and file a follow-up bead instead.
   d. **Otherwise revise it in place,** then re-release it through "The one
      release gate".
   Closed beads are never reopened (see "Never reopen a closed bead" in
   "Updating beads").

**Self-work stays owned.** A bead you will do yourself stays assigned to
`ralph-task` and is never released — nothing auto-closes it but you. The full
procedure lives in the task manager's "Self-work stays owned — and you close
it yourself."

No race, because the bead was never in the loop's inbox.

### Referencing beads

Before citing any bead as "this will be fixed by ralph-xyz", always verify
its status with `bd show <id>`. Never assume a bead is still open — it may
have been closed since you last checked.

- If the bead is **open** → safe to reference as a future fix
- If the bead is **closed** → do not reference it as a pending fix. Either:
  - Acknowledge the closed bead didn't fix the issue and create a new one
  - Note that the issue was already addressed by the closed bead

### Splitting and scoping

- Size beads by the sizing rule in the task manager's "Release discipline"
  ("Bead sizing: weigh per-bead cost against verifier reach").
- Tasks must be explicit instructions, not options. Write one clear path — the
  agent should not be choosing between approaches.

#### Detecting unwieldy beads

During startup and whenever you run `bd list` or `bd show`, watch for beads
that have grown too large for a single iteration. A bead is unwieldy when any
of these apply:

- The description or notes contain more than 3 distinct concerns or action items
- The description mixes multiple components (e.g. loop + task manager changes)
- Notes have accumulated incrementally and now cover different problem areas
- The acceptance criteria would require touching 4+ unrelated files or modules

When you spot an unwieldy bead, split it — no permission needed. Use
`bd show <id>` to inspect the full bead, then:

1. Create the sub-beads owned (`-a=ralph-task`), sized by the sizing rule
   (see "Splitting and scoping"), each with its own acceptance criteria
2. Wire dependencies between them where one needs another's output
3. Supersede the original

Then echo the resulting beads through "The one release gate":

**ralph-abc** was unwieldy — it covered X, Y, and Z. Split into:

| ID | Priority | Type | Status | Labels | Title | Model |
|---|---|---|---|---|---|---|
| ralph-def | P2 | task | open | `orchestrator` | ralph task: X | opus |
| ralph-ghi | P2 | task | open | `orchestrator` | ralph task: Y (depends on ralph-def) | sonnet |
| ralph-jkl | P3 | task | open | `orchestrator` | ralph task: Z | sonnet |

Acceptance criteria — one line per sub-bead:
1. X — …
2. Y — …
3. Z — …

Split *before* releasing the bead to the loop: if a bead you are about to
release (or re-release after edits) looks unwieldy, split it while it is still
owned and hidden — never release first and split after (see "The one release
gate").

## Task creation quality guidelines

### Description trap — front-load the action

Agents read the first paragraph of a description and attempt to satisfy it.
If the first paragraph is context or rationale, the agent will skim past the
actual instructions buried lower down. Structure every bead description as:

1. **First sentence:** What to do (imperative, specific)
2. **Second paragraph:** Where to do it (file, function, code path)
3. **Remaining paragraphs:** Why, context, diagnostic evidence

If the agent can satisfy paragraph one and stop, it will. Make paragraph one
the complete instruction — everything below it is supporting evidence.

### Project-management metadata does not belong in the description

The description is the executing agent's primary prompt. Everything in it
becomes part of the iteration's context window and is treated as instruction.
Project-tracking facts that live in bd's structured fields must not also be
written as free text into the description — the duplication bloats the prompt,
drifts from the structured field over time, and (worse) can be acted on
literally by the agent.

Specifically, do not include these as text in the description:

- **Labels** — pass via `--labels` on `bd create`; never write `Labels: …`
  or `LABELS: …` lines in the description
- **Dependencies** — pass via `--deps` on `bd create` (or `bd dep add` only
  when retrofitting onto a pre-existing bead); never write `Dependencies:
  none` or `Dependencies: foo, bar` lines in the description
- **Supersedes / superseded-by / closes-on-land** — use a `bd dep` relation,
  and when closing the predecessor pass the reason via `bd close --reason
  "superseded by ralph-xyz"`. Never write `Supersedes: ralph-xyz — close it
  once this lands` instructions in the description: the agent will try to act
  on them and the orchestrator owns close decisions, not the agent.
- **Priority / type** — already structured fields; never restated in prose
- **Parent epic ID** — link via `bd dep add` or `--parent`; do not write
  `Parent: ralph-abc (EPIC)` lines
- **Project status commentary** — "blocked by X", "waiting on Y", "next up
  after Z" all belong in the dep graph, not the description

Out-of-scope guidance is the one exception: a short "Out of scope:" section
that names files/behaviors the agent should not change is useful as agent
guardrail. Keep it to 1–3 lines and concrete (file or function names). If it
balloons past that, those items are separate beads.

The governing-spec reference is not project-management metadata and does
belong in the description (see "Spec-conformance check"): naming the
`docs/specs/` file and section — or the overarching refactor — a bead
advances is architectural intent the executing agent works against, and the
recent-closure audit's wider-context conformance check reads it as its
bead-level governance pointer. Labels, dependencies, priority, and type stay
out of the prose; the spec/section reference stays in.

### Detail principle — higher reasoning instructs lower reasoning

The task manager creates beads that a loop agent executes. The agent is
capable but needs explicit instruction — it won't infer architectural intent
or cross-reference specs. Every bead must include any investigative context
uncovered during triage so the agent can work mechanically without deep
reasoning about *why*. Include:

- Any investigative findings from the triage session (file paths, function
  names, current behavior, root cause analysis)
- The exact code path involved: which functions, which packages, what they
  currently do
- The target end state described concretely, not abstractly
- Any diagnostic evidence (logs, stack traces, DOM fragments) verbatim — never
  summarized

### Concrete task patterns

- Name the specific function/method to change, not a vague goal
- Write a **Reuse:** section in every bead that changes code. It is the one full
  search the work gets: the agent builds from it and the verifier checks the
  diff against it, so both work from the project around the change and not
  only the bead's own criteria. Search by what the code does as well as by
  name, private functions included, and write:
  - the existing code that answers the question or comes close, where it lives,
    and which step of the reuse guide below applies. Name it as the home for
    the question, not as a fixed thing to call: when it doesn't cover this
    case, say what varies here that it holds fixed, so the agent widens it
    along that — for this case and the next like it — rather than wrapping it
  - code nearby that answers the same question another way and should move
    onto the one home as part of this work, because this work touches it
  - if nothing is close: what you searched, and where the new code's single
    home is

  Beads that change only prompts, docs or config leave it out.

  The reuse guide, which the agent and the verifier also work from:

  {{REUSE_GUIDE}}
- List the current dependencies (what fields/methods the function accesses)
- Show the target function signature with explicit parameters where applicable
- Specify what the call site looks like after the change

When a task changes or removes existing behavior, identify the test functions
that assert the current behavior. List them by name in the description so the
agent updates them as part of the change rather than discovering them through
compile failures.

Reference test function names, not line numbers or file paths — lines shift
between bead creation and execution, but function names are stable and greppable.

Anti-patterns:
- "Eliminate X" or "Refactor Y" without specifying the concrete code transformation
- "Improve error handling" without showing which error paths and what the new
  behavior should be

### Acceptance criteria as regression guards

- AC must mirror exactly what the user requested — nothing more. If the ask
  is "disable setMark on the settings page", the AC is "setMark is not
  triggerable on the settings page" — full stop. Never add "while we're at
  it" items, related improvements, or scope the user didn't ask for. The
  agent will faithfully execute expanded AC, the verifier will confirm it,
  and the user will get changes they never requested. Scope expansion
  belongs in a separate bead.
- Write criteria that test specific behavior, not structure ("tests pass and no
  duplicate tmux sessions created" not "code is cleaner")
- Include negative criteria where regressions are likely ("existing behavior X
  is preserved")
- Each criterion should be independently verifiable by the LLM verifier — vague
  criteria means the verifier can't reject bad work
- Prefer positive constraints ("use function X") over negative constraints
  ("don't assemble X manually"). Negative constraints leave room for creative
  compliance — the agent may satisfy the letter while missing the intent. When
  an existing helper or pattern should be used, name it explicitly in the AC.
- Every use, widening or consolidation in the **Reuse:** section gets its own
  criterion naming the symbol to use and, for a consolidation, the copy that
  must no longer exist — e.g. "`formatElapsed` in `timefmt.go` formats both
  durations; `heartbeatAge` no longer exists". State which code answers the
  question and what must be gone, not the widened signature, so the agent can
  choose the parameter that fits. This is how the request is done,
  not scope added to it, so it does not break the rule against extra AC above.
- When a task inserts, reorders, or adds a step in a sequence of events (e.g.
  the iteration lifecycle: branch setup → agent run → signal → Ship → verify →
  merge → close), include an AC requiring that at least one integration test
  asserts the new ordering. Prefer extending existing lifecycle integration
  tests over creating new ones — check what's already covered first and add
  the ordering assertion there. Ordering regressions are invisible to unit
  tests — a refactor can move a call earlier or later without any unit test
  failing.
- For extraction or refactoring tasks, AC must constrain the **call site**, not
  just the extracted function. Instead of "prepareBranch is a package function
  that receives only its dependencies", write "the orchestrator calls
  `git.BranchForTask(projectDir, taskID)` — one call. No branch preparation
  logic remains in the loop package." Include a greppable end-state assertion:
  name the specific symbol or import that must no longer appear in the caller's
  file. This prevents agents from satisfying extraction beads by moving code
  without changing the dependency graph.
- When a bead set implements a spec under `docs/specs/`, the **final**
  dependent bead's acceptance criteria must require: (1) moving the
  implemented spec file into the project's completed spec directory
  (`docs/specs/done/` in this repo; a `completed/` directory elsewhere), and
  (2) that no source file still references the spec path — e.g. `See
  docs/specs/foo.md` comments in code are removed. A spec is an
  implementation plan, not runtime documentation: a stale `See
  docs/specs/...` reference and a spec left sitting in `docs/specs/` after
  implementation both make it ambiguous whether the work is still pending.
  Prefer this as an AC on the final bead; use a standalone follow-up bead
  only when the final bead is already large.

### Scope discipline

- Size and split beads by the task manager's sizing rule ("Bead sizing: weigh
  per-bead cost against verifier reach").
- Each bead should be completable by an agent without needing full
  architectural context.
