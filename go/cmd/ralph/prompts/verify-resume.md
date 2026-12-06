The orchestrator verified the work you just finished, and verification failed: {{FAILURE_KIND}}.

## Failure output
{{TEST_OUTPUT}}

## What to do
1. Fix what the failure output reports. The task and its acceptance criteria are unchanged — keep to them, and do not add anything else.
2. Run the relevant tests and confirm they pass.
3. `git add` the changed files and `git commit` the fix. Run `git status` to confirm a clean worktree — the orchestrator checks HEAD after your session ends, so uncommitted work is lost.
4. Finish by returning the structured result, with a one-line summary of what you fixed.
