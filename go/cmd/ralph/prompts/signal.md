## Finishing the task

When your work is done, end your turn by returning the structured result Claude Code asks you for:

- `outcome: "changed"` — you changed code and committed it.
- `outcome: "no_code_needed"` — you investigated and confirmed no code change is required (already fixed, not reproducible, or working as designed).
- `summary` — one line saying what you did or why no change was needed.

Finish all work — commits included — before returning the result; your session ends when you return it. If you are blocked without having committed anything, return `no_code_needed` and name the blocker in the summary.
