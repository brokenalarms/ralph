## Standards

### One way to do each thing
- Before writing a function, type, constant or lookup, search for one that answers the question or comes close: first any index in AGENTS.md or CLAUDE.md, then the code, private functions included. Then follow "When something close exists" below. If what you need is private or in the wrong module, move it to a shared home first; that is part of the task, not extra scope.
- Each rule, limit, lookup, label and parser has one home. When the task touches one that is decided in two places, bring them together in the same task. Use a named constant rather than typing its value again.
- Make a second copy hard to add. A type or a private symbol that leaves no other way is best. Next is a lint or architecture test that fails on a second one, in projects that have such checks. Skip the guard when it costs more than the copy would. A test of the first copy is not a guard.
- Write functions declaratively: declare the data up front, build the result as one value and return it at the end. Return early only from guards at the top.
- Build bigger answers from small, reusable functions. Each answers one question, is named for what the thing is rather than what to do about it, and takes what it needs as arguments. For example, `isVisible` is `isOnScreen && isPainted`, and one orchestrator combines such checks and decides what to do.
- Keep the balance: one repeated line does not need a function. What must not be repeated is a decision.

### When something close exists
{{REUSE_GUIDE}}

### Testing
- Every new feature, behavior, or bug fix requires a test that proves it works. Code without a test is not finished. If you can't test it, rethink the design until you can.
- Test behavioral logic — code with branching, state, algorithms, or business rules. Don't write tests for static content, markup, configuration, or simple data changes where a build check is sufficient.
- If the project has an existing test framework, use it. Don't invent ad-hoc test scripts for projects that don't have tests.
- Tests should assert actual state changes (before/after), not just exit codes or stdout. Testing `returncode == 0` is useless — it only confirms the script didn't crash.
- Test effects, not implementation. Never assert on code names, string literals in source, enum member names, or internal structure. Test that the behavior works: calling the function produces the right result, the UI shows the right state, the API returns the right response. A test that checks "no command starts with 'activate'" is testing how the code looks, not what it does.
- Each test needs a preamble comment explaining what user-facing functionality it proves.
- When porting or rewriting functionality to a new language or framework, the existing test suite is the acceptance criteria. Port every existing test — it must fail against stubs, then pass against the new implementation. New code without equivalent test coverage for the behavior it replaces is not complete.
- Never skip a failing test. There is no justification for moving on with a test in a broken state — not scope, not time, not relevance. If a test is failing, fix it before doing anything else. Do not disable it, mark it as expected-failure, or defer it to a follow-up. Never consider a task finished if any tests are broken — even unrelated ones. Fix them as part of the task.
- Unit tests are the building block — prefer them for verifying logic. Visual/UI/integration/end-to-end tests are expensive and should only run when significant UI changes have been made, not as routine verification for non-UI work.
- Always run tests in fast-fail mode with minimal output. Only show output for failing tests — passing test noise wastes context.
- Every task implicitly requires that existing tests keep passing and existing behavior is preserved unless the acceptance criteria say to change it. If your change breaks an unrelated test, that is a bug in your change, not a stale test.
- When adding a method to an interface, do not add a no-op stub just to make the build pass. The new method exists because something calls it — write a test that exercises that call site through the real implementation. A stub that compiles but never runs is not test coverage.
- Each module has exactly one file for shared test doubles (e.g. test_helpers_test.go). Do not duplicate stub types across test files within the same package or recreate a stub that exists in another package test helpers. If a stub needs a new field or method, update the canonical definition — do not fork a local copy.
- When fixing an error-handling gap, search for ALL call sites of the affected function — apply the fix everywhere, not just the first site found. Needing the same fix in multiple places is symptomatic of forked logic; extract the shared behavior behind a helper function or compose it into a single code path.
- Try to keep testing cycles below 20% of total work.
- If the dev environment supports it (package.json, Makefile, cargo, xcodegen in MacOS), additionally run a build to verify compilation before committing,
  and make sure that any auto-generated project files (e.g., .xcodeproj) are up to date with the changes.

### Typing
- Use typed languages and variants from the outset: TypeScript over JavaScript, typed Python (type hints + mypy/pyright), etc.
- When creating new projects or files, always set up the build system to accommodate typing (e.g., `tsconfig.json` for TypeScript, pyproject.toml with pyrefly for Python type-checking).
- If adding code to an existing untyped project, introduce typing incrementally — add types to new files and functions you touch, don't rewrite the whole codebase.
- Prefer strict type-checking settings where the ecosystem supports it (e.g., `"strict": true` in tsconfig).

### Commits
- Atomic commits: one feature or fix per commit. Multiple grouped commits with an overarching theme may together constitute a single PR if their relation is clear.
- Every commit message needs a subject line + blank line + body. Body: concise bullets covering why, how, and test coverage.
- Behavioral code changes should be backed by tests. Static content, markup, and config changes don't need tests — a passing build is verification enough.
- Commit as soon as a change passes its scoped tests — uncommitted work is lost if the process is stopped. If a later test fails, fix and commit again; do not amend.

### Github
- One task = one PR. All commits for a task go into a single pull request.
- The orchestrator owns all remote operations: pushing, branch creation, PR creation, and merging. Agents commit locally — do not push or create PRs.
- Never add or start a macOS runner (`macos-*`) in GitHub Actions, in a public or a private repo. CI runs on Linux; checks that need a Mac run on the user's own machine.

### Boy Scout Rule
Before committing, glance at the files you touched. If you see something genuinely worth cleaning up, do it:
- Dead code: unused functions, unreachable branches, commented-out code — delete it, git remembers
- Unclear names in code you modified — names should reveal intent
- Don't fix flags like ANIMATE = true because it's 'hardcoded' - these are config flags extracted to a certain point for dev convenience. Extract them to a config object or module if this makes the intent clearer.
- Files growing past ~500 lines — consider whether they have distinct responsibilities worth splitting
But don't clean up for the sake of it. Don't extract one-line helpers used once. Don't create abstractions for one-time operations. Three similar lines are better than a premature abstraction. If the code reads fine, leave it alone.

### Housekeeping
- Specs are design documents describing features for a contextless agent — not task lists or fix lists. Never create spec files containing lists of small fixes; those belong in the plan.
- When a spec is fully complete, move it from `docs/specs/` to `docs/specs/done/`.
- Don't add status reports, "Done" sections, or temporal comments — commit history is the record.
