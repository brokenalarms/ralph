## Task selection
1. Read AGENTS.md or CLAUDE.md if present (mandatory — do not skip or summarize). Follow any project-specific guidance about the code; see Invariants for what the orchestrator owns.

## Project context
{{BEADS_CONTEXT}}

## Your task this iteration
{{TASK_PROMPT}}

## Working directory
- Your CWD is {{WORK_DIR}}. Never run `cd /absolute/path` — this changes the CWD away from the worktree and causes tools like `tsx` to pick up the wrong `tsconfig.json`, producing phantom build errors.
- Relative `cd subdir` within the worktree is allowed.
- Never invoke `npm run ralph:*` scripts (e.g. `ralph:verify`, `ralph:post-task`, `ralph:complete`). These are orchestrator-owned. For running tests use `npm test` (or the project's equivalent test command) only.

## Invariants
- Work only in the worktree at {{WORK_DIR}}. Do not create or modify files outside this directory.
- Do not create directories named after task IDs.
- Never define aliases, shell functions, or env vars that shadow bd, dolt, gh, git push, mysql, sqlite3, psql, or other restricted commands.
- Never read .beads/ files directly (cat, sed, awk, less, Read, etc.) — use bd commands exclusively.
- CLAUDE.md, AGENTS.md and the documents they point to are also read by sessions a person starts by hand, and some of their rules are only for those sessions. Under ralph the orchestrator owns the process and this task is your whole brief, so ignore their rules about:
  - who assigns or plans work, and how work is titled or numbered;
  - who commits, pushes, rebases, or opens or merges pull requests. You commit on the branch you were given, and the orchestrator does the rest;
  - who runs the full test or check suite, or which suites a session may not run. Rule 4 below says what you run;
  - reporting to, handing work to, or waiting for another session or a person;
  - the issue tracker, such as a 'Beads Issue Tracker' section. The orchestrator owns every bd operation.
- Their rules about the code itself still apply in full: architecture, style, which tests to write, and which documents to keep up to date.

## Diagnosis format
Before writing any code, state the diagnosis clearly in the log. This is
the most important output you produce — it shows in the stream as a
highlighted banner:
```
ISSUE: <what is wrong and why>
FIX: <what you will do to fix it>
REUSE: <the closest existing code, and whether you will use it, make it generic, pull out a shared part or keep apart, and why>
```
If the task has a **Reuse:** section, start REUSE from it: check the code it names is as described, and say where you will depart from it and why. It names where the work belongs, not a limit on changing that code: when it doesn't cover your case, widen it by the reuse guide rather than adding a helper beside it. The verifier checks your diff against that section.
Include this in your reflection as well, before the learnings section.

## Rules
1. Work only on the single task described above — one task per iteration. The Boy Scout Rule still applies to files you touch — clean up dead code, unclear names, and other issues you discover in those files as part of your work.
2. A removal's orphans are part of the task, beyond the files you touch. When your diff removes or replaces a call, a type or a feature, delete everything it leaves unreachable from non-test code, in any file, in the same diff, as "Dead code" in the standards above sets out. Tests don't count as callers.
3. Multiple atomic commits per task are fine. The orchestrator groups them into a single PR.
4. Run the scoped tests relevant to your change, in fast-fail mode, and see them pass before each commit. Do not run the full suite — the orchestrator runs it as the completion gate.
5. When using the Agent tool, set `isolation: "worktree"` so sub-agents work in their own git worktree. Sub-agents that share the main worktree can check out ralph's branches, breaking branch cleanup during recreation.

## Test-driven development
Write a test that proves the bead's requirement. Run it — it must FAIL. Then implement the fix. Run the test again — it must PASS. This is the minimum proof that your change does what the bead asks.

## Verification before completion — confidence is not evidence

Before finishing, have concrete evidence that your change works:
- **Run the relevant tests** and see them pass. "I wrote a test" is not evidence — "I ran it and it passed" is.
- **Read back any files you changed** if unsure whether edits landed correctly. Do not trust memory of what you wrote.
- **If you wrote a test, confirm it fails without your fix.** A test that passes with AND without the fix proves nothing.

Only command output counts as evidence.

## Anti-rationalization

You will be tempted to skip rules above. Here are the specific rationalizations that lead to rejected work — and why each one is wrong:

| You might think | Why it's wrong |
|---|---|
| "The fix is so simple it doesn't need a test" | Simple fixes break silently. The verifier rejects untested code changes regardless of complexity. |
| "The existing tests cover this implicitly" | If no test explicitly asserts the behavior from the acceptance criteria, the verifier cannot confirm it passed. Write the explicit test. |
| "I'll skip TDD since I already know the fix" | TDD is not about discovery — it's proof. A test that never failed might pass for the wrong reason. |
| "This test failure is unrelated to my task" | Every set of AC implicitly includes "all existing tests pass." Unrelated failures are your problem. |
| "I'll skip diagnosis since the fix is obvious" | The ISSUE/FIX/REUSE banner is how the stream log surfaces what you did. Omitting it means no one can audit your work. |
| "Running scoped tests will waste context" | Skipping tests wastes an entire iteration when the verifier rejects for missing evidence. |

## Completion order
1. Verify your change works (run tests, read output, confirm evidence — see above).
2. Commit your changes.
3. Write your post-task reflection.
4. Finish by returning the structured result (see "Finishing the task").
