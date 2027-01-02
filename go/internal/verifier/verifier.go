// Package verifier provides the post-signal verification operations used by
// the execution loop. It is a peer module of internal/loop: constructed once
// in cmd/ralph/main.go, passed into loop.Modules, and called by the loop via
// its stateless public API.
//
// Verifier exposes individual operations (run tests, compile check, LLM
// verify, spawn fix-agent subprocesses) rather than an all-in-one OnComplete
// entry point. The loop orchestrates these operations: it fetches fresh
// HEAD/diff from its own git module between calls, tracks retry counters as
// local variables, and writes state-store side effects. Verifier never holds
// a reference to the git/state/tasks modules — its one exception is calling
// git.TreeHash/git.WorktreeClean, two stateless data-only queries (no
// git.Ops, no module instance) used to key the green-tree test cache.
//
// Verifier owns two submodules at construction time:
//
//   - newRunner: a factory that produces fix-agent subprocess runners. In
//     production it returns *agent.Runner; in tests it returns a stub.
//   - querier: the one-shot LLM query function used for LLM verification. In
//     production it shells out to `claude --print` and returns the
//     structured verdict; in tests it returns canned verdict JSON.
//
// Both submodules are explicit constructor parameters (not Config function
// fields). See docs/specs/orchestrator-modules.md for the peer-module rule.
package verifier

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/brokenalarms/ralph/internal/agent"
	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/verify"
)

// HeartbeatInterval is how often a heartbeat line is emitted while tests run.
// Exported so tests can override it.
var HeartbeatInterval = 30 * time.Second

// formatHeartbeatElapsed truncates elapsed to whole seconds for the
// heartbeat log line, so ticker jitter of a few milliseconds past a tick
// (e.g. 30.001s) doesn't leak sub-second noise into the printed duration.
func formatHeartbeatElapsed(elapsed time.Duration) string {
	return elapsed.Truncate(time.Second).String()
}

// Runner is the minimal subprocess interface verifier uses for fix agents.
// Verifier only calls Run on fix-agent runners — it never calls StopStreaming
// or InjectMessage on them, so this is narrower than the loop's claudeRunner
// interface. The default factory returns a *agent.Runner.
type Runner interface {
	Run(cfg claude.RunConfig) (claude.Result, error)
}

// Config holds the verifier's configuration as pure data. No function
// fields, no module references. Per-call data (diffs, task metadata, etc.)
// flows in through method arguments, not through Config.
type Config struct {
	ProjectDir            string
	ConfigVerify          string // when non-empty, used as the verify command instead of detecting ralph:verify scripts
	VerifyModel           string
	VerifyEscalationModel string
	FixModel              string // model for fix agents, from attempt 1; defaults to ModelOpus
	MaxBudgetUSD          float64
	FallbackModel         string
	PromptsDir            string
	RalphDir              string
	Timeouts              claude.Timeouts
	TestIdleTimeout       time.Duration
	CompileCheckTimeout   time.Duration
}

// RunnerFactory produces a fresh fix-agent runner on each call. Verifier
// owns one of these as a submodule — the fix-agent runner is intrinsic to
// what verifier does (same relationship git has to github). Defined as an
// interface, consistent with its sibling submodule Querier, rather than a
// func-typed field.
type RunnerFactory interface {
	New() Runner
}

// RunnerFactoryFunc adapts a plain function to the RunnerFactory interface,
// the same way http.HandlerFunc adapts a function to http.Handler. Tests
// build a RunnerFactory this way without a dedicated named type per stub.
type RunnerFactoryFunc func() Runner

func (f RunnerFactoryFunc) New() Runner { return f() }

// Querier is verifier's local interface for one-shot LLM queries. Defined
// here (not imported from elsewhere) so verifier holds no peer-module
// references — same dependency-inversion pattern git uses with StateStore.
// In production *agent.Runner satisfies this interface via its Query
// method, returning the query's structured output; tests provide stubs that
// return canned verdict JSON.
type Querier interface {
	Query(ctx context.Context, cfg claude.QueryConfig) (json.RawMessage, error)
}

// verdictSchema is the --json-schema every LLM verification query is given.
const verdictSchema = `{"type":"object","properties":{"verdict":{"type":"string","enum":["approve","revise","reject"]},"reason":{"type":"string"}},"required":["verdict","reason"],"additionalProperties":false}`

type verdictKind string

const (
	verdictApprove verdictKind = "approve"
	verdictReject  verdictKind = "reject"
	// verdictRevise is a nit, an existing problem in touched code, or a judgement
	// call on reuse or fit. It sends the work back once
	// and never blocks it after that.
	verdictRevise verdictKind = "revise"
)

type verdict struct {
	Verdict verdictKind `json:"verdict"`
	Reason  string      `json:"reason"`
}

// decodeVerdict maps the verifier's structured output onto a Result. A revise
// verdict fails the first attempt, so the agent sees the suggestion, and passes
// any later one, because the agent has then had its say. ok is
// false when the output does not decode or names an unknown verdict.
func (v *Verifier) decodeVerdict(raw json.RawMessage, attempt int) (verify.Result, bool) {
	var answer verdict
	if err := json.Unmarshal(raw, &answer); err != nil {
		return verify.Result{}, false
	}
	reason := strings.TrimSpace(answer.Reason)
	switch answer.Verdict {
	case verdictApprove:
		return verify.Result{Passed: true, Reason: "LLM verified: " + reason}, true
	case verdictRevise:
		if attempt > 1 {
			return verify.Result{Passed: true, Reason: "LLM verified, suggestion left open: " + reason}, true
		}
		return verify.Result{
			Passed:  false,
			Reason:  "LLM verification suggests a change: " + reason,
			Details: reason + "\n\n" + v.statusFragment("status-verify-revise.md"),
		}, true
	case verdictReject:
		return verify.Result{Passed: false, Reason: "LLM verification rejected: " + reason, Details: reason}, true
	default:
		return verify.Result{}, false
	}
}

// Verifier owns the individual verification operations. It holds its
// configuration, a logger, and two submodules: a fix-agent runner factory
// and an LLM querier. It holds no peer-module references and no function
// hooks for behavior injection — the submodules are explicit constructor
// parameters. Verifier never reaches into git, state, or taskBackend.
type Verifier struct {
	cfg       Config
	logger    *logging.Logger
	newRunner RunnerFactory
	querier   Querier

	// greenCache records the last tree hash a full RunTests/RunBaselineTests
	// run passed on, keyed by the dir it ran in. A later RunTests call for the
	// same dir whose current tree hash matches AND whose worktree is clean is
	// a cache hit — it returns the recorded pass without invoking the test
	// command. Not persisted across process restarts (out of scope for this
	// in-process cache).
	greenCacheMu   sync.Mutex
	greenCacheDir  string
	greenCacheTree string
}

// New creates a Verifier from a pure-data Config, a logger, an explicit
// fix-agent runner factory, and an explicit LLM querier. When newRunner is
// nil it defaults to an agent.Runner built from cfg. When querier is nil
// it also defaults to one, which satisfies the Querier interface via its
// Query method. Tests pass their own stubs —
// these are the ONLY behavioral injection points, and they are explicit
// constructor parameters, not Config fields. cfg.ProjectDir is forwarded
// so every spawned agent enforces the workDir != projectDir invariant.
func New(cfg Config, logger *logging.Logger, newRunner RunnerFactory, querier Querier) *Verifier {
	agentCfg := agent.Config{
		Logger:        logger,
		ProjectDir:    cfg.ProjectDir,
		MaxBudgetUSD:  cfg.MaxBudgetUSD,
		FallbackModel: cfg.FallbackModel,
	}
	if newRunner == nil {
		newRunner = RunnerFactoryFunc(func() Runner { return agent.New(agentCfg) })
	}
	if querier == nil {
		querier = agent.New(agentCfg)
	}
	if cfg.TestIdleTimeout == 0 {
		cfg.TestIdleTimeout = verify.DefaultTestIdleTimeout
	}
	if cfg.CompileCheckTimeout == 0 {
		cfg.CompileCheckTimeout = 60 * time.Second
	}
	return &Verifier{cfg: cfg, logger: logger, newRunner: newRunner, querier: querier}
}

// RunTests runs the ralph:verify test suite in dir with a heartbeat log line
// every HeartbeatInterval. Verifier owns the start/result narrative for its
// own operation; callers (Loop) only log orchestration concerns like retry
// counters. Returns the test result and elapsed duration.
//
// changedFiles, the files the task branch changes against its base, reaches
// the verify command as CHANGED_FILES so a project's command can run only the
// checks those files need.
func (v *Verifier) RunTests(ctx context.Context, dir string, changedFiles []string) (verify.Result, time.Duration) {
	if tree, ok := v.checkGreenCache(dir); ok {
		v.logger.Emit(logging.Opts{Domain: logging.Test}, "Tests cached: tree %s already green", tree)
		return verify.Result{Passed: true, Reason: "cached: tree " + tree + " already green"}, 0
	}

	v.logger.Emit(logging.Opts{Domain: logging.Test}, "Running verify command...")

	result, elapsed := v.runTestSuite(ctx, dir, changedFiles)

	switch {
	case result.ScriptMissing:
		v.logger.Emit(logging.Opts{Domain: logging.Test, Level: logging.Error}, "ralph:verify script not found — cannot verify")
	case result.Passed:
		v.logger.Emit(logging.Opts{Domain: logging.Test}, "Verify command passed (%s)", elapsed)
	default:
		v.logger.Emit(logging.Opts{Domain: logging.Test, Level: logging.Warn}, "Verify command failed (%s): %s", elapsed, result.Reason)
	}

	return result, elapsed
}

// runTestSuite executes the ralph:verify test command in dir with a
// heartbeat log line every HeartbeatInterval, and records the green-tree
// cache on a pass. This is the single execution path shared by RunTests
// (post-agent/pre-push) and RunBaselineTests (start-of-iteration) — cache-hit
// short-circuiting and pass/fail logging stay with each caller since their
// log wording differs.
func (v *Verifier) runTestSuite(ctx context.Context, dir string, changedFiles []string) (verify.Result, time.Duration) {
	start := time.Now()
	progress := &verify.Progress{}
	done := make(chan struct{})
	defer close(done)

	go func() {
		ticker := time.NewTicker(HeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				v.logger.Emit(logging.Opts{Domain: logging.Test},
					"Verify command still running... (%s elapsed)%s", formatHeartbeatElapsed(time.Since(start)), latestOutputSuffix(progress.Latest()))
			}
		}
	}()

	result := verify.RunTests(ctx, verify.RunTestsOpts{
		IdleTimeout:  v.cfg.TestIdleTimeout,
		ConfigVerify: v.cfg.ConfigVerify,
		Dirs:         []string{dir},
		Progress:     progress,
		ChangedFiles: changedFiles,
	})
	elapsed := time.Since(start).Truncate(time.Millisecond)
	if result.Passed {
		v.recordGreenCache(dir)
	}
	return result, elapsed
}

// latestOutputMaxLen caps the output line a heartbeat repeats, so a long
// compiler command line never floods the log.
const latestOutputMaxLen = 120

// latestOutputSuffix formats the verify command's latest output line for the
// heartbeat, so a long run shows whether it is building or testing.
func latestOutputSuffix(line string) string {
	if line == "" {
		return ""
	}
	if r := []rune(line); len(r) > latestOutputMaxLen {
		line = string(r[:latestOutputMaxLen]) + "…"
	}
	return " — last output: " + line
}

// checkGreenCache reports whether dir's current tree hash matches the last
// recorded green run for dir and the worktree is clean. Returns the tree
// hash and true on a cache hit. A dirty worktree, a changed tree, or a dir
// mismatch (including non-git dirs, where TreeHash returns "") is always a
// miss — real work never reads a stale cache.
func (v *Verifier) checkGreenCache(dir string) (string, bool) {
	v.greenCacheMu.Lock()
	cachedDir, cachedTree := v.greenCacheDir, v.greenCacheTree
	v.greenCacheMu.Unlock()

	if cachedTree == "" || cachedDir != dir {
		return "", false
	}
	tree := git.TreeHash(dir)
	if tree == "" || tree != cachedTree {
		return "", false
	}
	if !git.WorktreeClean(dir) {
		return "", false
	}
	return tree, true
}

// recordGreenCache records dir's current tree hash as the last known green
// run. Called only after a passing test run. A hash that cannot be computed
// (non-git dir) simply clears any prior cache for dir rather than recording
// a bad key.
func (v *Verifier) recordGreenCache(dir string) {
	tree := git.TreeHash(dir)
	v.greenCacheMu.Lock()
	defer v.greenCacheMu.Unlock()
	if tree == "" {
		if v.greenCacheDir == dir {
			v.greenCacheDir, v.greenCacheTree = "", ""
		}
		return
	}
	v.greenCacheDir, v.greenCacheTree = dir, tree
}

// SeedGreenCache primes the in-memory cache with a (dir, tree) pair read
// from a prior session's persisted state, so a freshly constructed Verifier
// (a new loop process) can hit the cache on its very first check instead of
// only ever missing until it records its own green run. checkGreenCache
// still re-verifies the seeded tree against the live worktree (current tree
// hash + clean status) before treating it as a hit, so a stale or mismatched
// seed is safely ignored.
func (v *Verifier) SeedGreenCache(dir, tree string) {
	v.greenCacheMu.Lock()
	defer v.greenCacheMu.Unlock()
	v.greenCacheDir, v.greenCacheTree = dir, tree
}

// GreenCache returns the current in-memory cache's (dir, tree) pair, or two
// empty strings if no green run has been recorded yet. Callers (Loop) use
// this to persist the cache to state.json after a green run, so it survives
// a process restart.
func (v *Verifier) GreenCache() (dir, tree string) {
	v.greenCacheMu.Lock()
	defer v.greenCacheMu.Unlock()
	return v.greenCacheDir, v.greenCacheTree
}

// CompileCheck runs the build/type check (go build / tsc --noEmit) in dir.
// Verifier owns its own start/result narrative; callers only log
// orchestration concerns.
func (v *Verifier) CompileCheck(ctx context.Context, dir string) verify.Result {
	v.logger.Emit(logging.Opts{Domain: logging.Build}, "Running compile check...")
	result := verify.CompileCheck(ctx, v.cfg.CompileCheckTimeout, dir)
	if result.Passed {
		v.logger.Emit(logging.Opts{Domain: logging.Build}, "Compile check passed")
	} else {
		v.logger.Emit(logging.Opts{Domain: logging.Build, Level: logging.Warn}, "Compile check failed: %s", result.Reason)
	}
	return result
}

// LLMVerifyOpts carries per-call inputs to LLMVerify. Pure data — no
// callbacks, no module references. The diff is pre-fetched by Loop and
// passed in as a string.
type LLMVerifyOpts struct {
	Ctx         context.Context
	WorkDir     string
	TaskID      string
	Title       string
	Description string
	Acceptance  string
	Diff        string
	DiffSource  string
	// Attempt is the 1-indexed attempt number within a single verification
	// flow; attempt 1 uses the base verify model, subsequent attempts
	// escalate to the escalation model.
	Attempt int
	// NoCodeNeeded is true when the agent claimed no code changes are
	// required. When set with an empty Diff, the verifier spawns a
	// tool-using query to read the codebase and confirm the acceptance
	// criteria are already met, instead of auto-passing.
	NoCodeNeeded bool
	// AgentSummary is the agent's explanation of why no code is needed.
	AgentSummary string
	// TestOutcome is the orchestrator's test result for this tree; the zero
	// value is treated as TestsNotRun.
	TestOutcome verify.TestOutcome
}

// searchTools lets every LLM verification read the codebase: to confirm a
// no-code-needed claim, and to find existing code that a diff repeats.
var searchTools = []string{"Read", "Grep", "Glob"}

var testOutcomeFragments = map[verify.TestOutcome]string{
	verify.TestsPassed:           "status-verify-tests-passed.md",
	verify.TestsFailed:           "status-verify-tests-failed.md",
	verify.TestsSkippedNoCommand: "status-verify-tests-skipped.md",
	verify.TestsNotRun:           "status-verify-tests-not-run.md",
}

func (v *Verifier) testOutcomeFragment(outcome verify.TestOutcome) string {
	name, ok := testOutcomeFragments[outcome]
	if !ok {
		name = testOutcomeFragments[verify.TestsNotRun]
	}
	return v.statusFragment(name)
}

// LLMVerify runs LLM verification with the given opts. It selects the
// appropriate model, builds the prompt via verify.BuildReviewPrompt (pure
// helper), calls v.querier (verifier's submodule) to actually run the LLM,
// then decodes its structured verdict.
// Verifier owns the start/result narrative — callers (Loop) only log
// orchestration concerns like retry counters. The returned Result reports
// whether the LLM approved the diff. The selected model is returned
// alongside so callers can include it in orchestration logs.
//
// An empty Diff short-circuits to NoDiff: the agent confirmed completion
// but no PR/diff exists to verify. A missing review template, a failed
// query, or an undecodable verdict yields an Inconclusive result — never a
// pass — so the caller aborts instead of approving unverified work.
func (v *Verifier) LLMVerify(opts LLMVerifyOpts) (verify.Result, string) {
	model := v.verifyModel(opts.Attempt)

	if opts.Diff == "" && !opts.NoCodeNeeded {
		return verify.Result{Passed: true, NoDiff: true, Reason: "no PR found and no new commits — agent confirms task complete"}, model
	}

	var prompt string
	if opts.NoCodeNeeded {
		// Agent claimed no code changes needed. The verifier reads the
		// codebase to confirm the acceptance criteria are already met.
		prompt = v.loadVerifyPrompt("verify-no-code-needed.md", map[string]string{
			"{{TASK_TITLE}}":          opts.Title,
			"{{TASK_DESCRIPTION}}":    opts.Description,
			"{{ACCEPTANCE_CRITERIA}}": opts.Acceptance,
			"{{AGENT_SUMMARY}}":       opts.AgentSummary,
			"{{TEST_OUTCOME}}":        v.testOutcomeFragment(opts.TestOutcome),
		})
		v.logger.Emit(logging.Opts{Domain: logging.LLM, Model: model}, "Verifying no-code-needed claim...")
	} else {
		var buildErr error
		prompt, buildErr = verify.BuildReviewPrompt(verify.ReviewPromptInput{
			PromptsDir:  v.cfg.PromptsDir,
			Title:       opts.Title,
			Description: opts.Description,
			Acceptance:  opts.Acceptance,
			Diff:        opts.Diff,
			DiffSource:  opts.DiffSource,
			TestOutcome: v.testOutcomeFragment(opts.TestOutcome),
		})
		if buildErr != nil {
			return v.inconclusive(model, "review prompt unavailable: "+buildErr.Error()), model
		}
		v.logger.Emit(logging.Opts{Domain: logging.LLM, Model: model}, "Running LLM verification...")
	}

	raw, err := v.querier.Query(opts.Ctx, claude.QueryConfig{
		WorkDir:      opts.WorkDir,
		Prompt:       prompt,
		Model:        model,
		Schema:       verdictSchema,
		AllowedTools: searchTools,
	})
	if err != nil {
		return v.inconclusive(model, "query failed: "+err.Error()), model
	}

	result, ok := v.decodeVerdict(raw, opts.Attempt)
	if !ok {
		return v.inconclusive(model, "verdict did not decode: "+string(raw)), model
	}
	if result.Passed {
		v.logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Success, Model: model}, "%s", result.Reason)
	} else {
		v.logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Error, Model: model}, "%s", result.Reason)
	}

	return result, model
}

func (v *Verifier) inconclusive(model, cause string) verify.Result {
	v.logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Error, Model: model}, "LLM verification inconclusive: %s", cause)
	return verify.Result{Passed: false, Inconclusive: true, Reason: "LLM verification inconclusive: " + cause}
}

// verifyModel returns the model for the given 1-indexed attempt number.
// Attempt 1 uses VerifyModel (haiku); subsequent attempts escalate to
// VerifyEscalationModel (sonnet).
func (v *Verifier) verifyModel(attempt int) string {
	var model string
	if attempt <= 1 {
		model = v.cfg.VerifyModel
		if model == "" {
			model = verify.ModelHaiku
		}
	} else {
		model = v.cfg.VerifyEscalationModel
		if model == "" {
			model = verify.ModelSonnet
		}
	}
	return model
}

// FixModel returns the model fix agents use, from their first attempt.
// The attempt parameter is retained for signature stability with other
// per-attempt selectors (e.g. verifyModel); fix agents no longer escalate
// across attempts. Exported so callers (e.g. loop pipeline logging) can
// reference the same model the fix agent will use.
func (v *Verifier) FixModel(_ int) string {
	model := v.cfg.FixModel
	if model == "" {
		model = verify.ModelOpus
	}
	return model
}

// FixAgentResult is the result of a fix-agent spawn. It is an alias for
// claude.Result so callers can reference it without importing the claude
// package directly.
type FixAgentResult = claude.Result

// FixAgentInput is the data-only input for SpawnFixAgent. Template is the
// prompt template filename; Vars holds its substitution map.
// Attempt drives FixModel selection; Description tags log lines (defaults to
// the template name when empty).
type FixAgentInput struct {
	Ctx         context.Context
	Template    string
	Vars        map[string]string
	Attempt     int
	WorkDir     string
	RawLogPath  string
	Description string
}

// SpawnFixAgent loads in.Template, substitutes in.Vars, and spawns a
// fix-agent subprocess. Model is chosen by FixModel(in.Attempt). Returns the
// agent result so the caller can check Completed.
func (v *Verifier) SpawnFixAgent(in FixAgentInput) FixAgentResult {
	prompt := v.loadVerifyPrompt(in.Template, in.Vars)
	desc := in.Description
	if desc == "" {
		desc = strings.TrimSuffix(in.Template, ".md")
	}
	return v.runFixAgent(fixAgentRun{
		ctx:         in.Ctx,
		announce:    "Spawning fix agent",
		role:        "Fix agent",
		description: desc,
		prompt:      prompt,
		workDir:     in.WorkDir,
		rawLogPath:  in.RawLogPath,
		model:       v.FixModel(in.Attempt),
	})
}

// resumePromptTemplate is the message sent to a resumed iteration session
// when verification rejects its work.
const resumePromptTemplate = "verify-resume.md"

// ResumeInput is the data-only input for ResumeIterationAgent. SessionID and
// Model identify the iteration agent's session and the model it ran on;
// FailureKind names what verification rejected and FailureOutput is the
// failure detail shown to the agent.
type ResumeInput struct {
	Ctx           context.Context
	SessionID     string
	Model         string
	Effort        string
	FailureKind   string
	FailureOutput string
	WorkDir       string
	RawLogPath    string
	// Schema is the completion schema the resumed session answers with; empty
	// means claude.CompletionSchema.
	Schema string
	// Template is the prompt template for the message; empty means the
	// verification-failure message. Vars holds any substitutions it needs
	// beyond the failure kind and output.
	Template string
	Vars     map[string]string
}

// ResumeIterationAgent continues the iteration agent's own session with the
// verification failure, so the agent that wrote the code repairs it with its
// full context. A result with ResumeFailed means the session could not be
// resumed and no fix was attempted.
func (v *Verifier) ResumeIterationAgent(in ResumeInput) FixAgentResult {
	template := in.Template
	if template == "" {
		template = resumePromptTemplate
	}
	vars := map[string]string{
		"{{FAILURE_KIND}}": in.FailureKind,
		"{{TEST_OUTPUT}}":  in.FailureOutput,
	}
	for k, val := range in.Vars {
		vars[k] = val
	}
	prompt := v.loadVerifyPrompt(template, vars)
	return v.runFixAgent(fixAgentRun{
		ctx:             in.Ctx,
		announce:        "Resuming iteration session to fix",
		role:            "Resumed iteration agent",
		description:     in.FailureKind,
		prompt:          prompt,
		workDir:         in.WorkDir,
		rawLogPath:      in.RawLogPath,
		model:           in.Model,
		effort:          in.Effort,
		resumeSessionID: in.SessionID,
		schema:          in.Schema,
	})
}

// BaselineInput holds inputs for RunBaselineTests.
type BaselineInput struct {
	Ctx     context.Context
	WorkDir string // live per-task worktree directory; empty skips baseline tests
}

// BaselineResult reports the outcome of the baseline test and compile
// checks run at the start of an iteration. Loop uses Message in the agent
// prompt and TestPassed / CompilePassed to decide what to write to the
// state store.
type BaselineResult struct {
	Message        string // human-readable status message appended to agent prompt
	TestResult     verify.Result
	CompileResult  verify.Result
	TestElapsed    time.Duration
	CompileElapsed time.Duration
}

// RunBaselineTests runs the full test suite and compile check before handing
// off to the agent — the run that establishes the known-green state of the
// world at the start of an iteration. Test execution (heartbeat, green-tree
// cache check/write) shares the same runTestSuite path RunTests uses; only
// the start-of-run log line and pass/fail messaging differ, since this run
// also builds the agent-facing status message. Returns a structured result
// so Loop can both log progress and write test_result state without verifier
// reaching into the state module.
func (v *Verifier) RunBaselineTests(in BaselineInput) BaselineResult {
	if in.WorkDir == "" {
		return BaselineResult{}
	}

	out := BaselineResult{}

	if tree, ok := v.checkGreenCache(in.WorkDir); ok {
		v.logger.Emit(logging.Opts{Domain: logging.Test}, "Tests cached: tree %s already green", tree)
		out.TestResult = verify.Result{Passed: true, Reason: "cached: tree " + tree + " already green"}
		out.Message += "\n" + v.statusFragment("status-tests-pass.md")
		return v.runBaselineCompileCheck(in, out)
	}

	tc := verify.DetectTestCommand(v.cfg.ConfigVerify, in.WorkDir)
	if tc != nil {
		source := "config.toml"
		if v.cfg.ConfigVerify == "" {
			if tc.Cmd == "make" {
				source = "Makefile"
			} else {
				source = "package.json"
			}
		}
		command := tc.Cmd + " " + strings.Join(tc.Args, " ")
		v.logger.Emit(logging.Opts{Domain: logging.Test}, "Running verify command: %s (from %s in %s)", command, source, tc.Dir)
	} else {
		v.logger.Emit(logging.Opts{Domain: logging.Test}, "Running baseline verify command...")
	}

	// No CHANGED_FILES: the baseline checks the whole base before any change.
	result, elapsed := v.runTestSuite(in.Ctx, in.WorkDir, nil)
	out.TestResult = result
	out.TestElapsed = elapsed

	if result.Passed {
		v.logger.Emit(logging.Opts{Domain: logging.Test, Level: logging.Success}, "Baseline verify command: passed (%s, %s)", result.Command, out.TestElapsed)
		out.Message += "\n" + v.statusFragment("status-tests-pass.md")
	} else if result.ScriptMissing {
		v.logger.Emit(logging.Opts{Domain: logging.Test, Level: logging.Error}, "ralph:verify script not found — skipping test suite")
	} else {
		cmdInfo := result.Command
		if cmdInfo == "" {
			cmdInfo = "unknown command"
		}
		v.logger.Emit(logging.Opts{Domain: logging.Test, Level: logging.Warn}, "Baseline verify command: failures detected (%s, %s, %s)", cmdInfo, result.Reason, out.TestElapsed)
		out.Message += "\n" + v.statusFragment("status-tests-failing.md")
		if result.Details != "" {
			details := result.Details
			lines := strings.Split(details, "\n")
			if len(lines) > 20 {
				details = strings.Join(lines[len(lines)-20:], "\n")
			}
			out.Message += "\n  Failure output:\n  " + strings.ReplaceAll(details, "\n", "\n  ")
		}
	}

	return v.runBaselineCompileCheck(in, out)
}

// runBaselineCompileCheck runs the compile/build check and appends its
// status to out.Message. Split out of RunBaselineTests so a test-cache hit
// can skip straight to the compile check without duplicating this tail.
func (v *Verifier) runBaselineCompileCheck(in BaselineInput, out BaselineResult) BaselineResult {
	compileStart := time.Now()
	compileResult := verify.CompileCheck(in.Ctx, v.cfg.CompileCheckTimeout, in.WorkDir)
	out.CompileResult = compileResult
	out.CompileElapsed = time.Since(compileStart).Truncate(10 * time.Millisecond)

	if compileResult.Command != "" {
		v.logger.Emit(logging.Opts{Domain: logging.Build}, "Using: %s (in %s)", compileResult.Command, compileResult.Dir)
	}

	if compileResult.Passed {
		cmdInfo := compileResult.Command
		if cmdInfo == "" {
			cmdInfo = "skipped"
		}
		v.logger.Emit(logging.Opts{Domain: logging.Build, Level: logging.Success}, "Baseline compile check: passing (%s, %s)", cmdInfo, out.CompileElapsed)
	} else {
		cmdInfo := compileResult.Command
		if cmdInfo == "" {
			cmdInfo = "unknown command"
		}
		v.logger.Emit(logging.Opts{Domain: logging.Build, Level: logging.Warn}, "Baseline compile check: failures detected (%s, %s, %s)", cmdInfo, compileResult.Reason, out.CompileElapsed)
		out.Message += "\n" + v.statusFragment("status-build-failing.md")
		details := compileResult.Details
		if details == "" {
			details = compileResult.Reason
		}
		if details != "" {
			lines := strings.Split(details, "\n")
			if len(lines) > 20 {
				details = strings.Join(lines[len(lines)-20:], "\n")
			}
			out.Message += "\n  Compile errors:\n  " + strings.ReplaceAll(details, "\n", "\n  ")
		}
	}

	return out
}

// fixAgentRun describes one agent process that repairs rejected work: a cold
// fix agent, or (resumeSessionID set) the iteration agent's resumed session.
// announce is the log line emitted before the run; role labels the agent in
// the outcome log lines.
type fixAgentRun struct {
	ctx             context.Context
	announce        string
	role            string
	description     string
	prompt          string
	workDir         string
	rawLogPath      string
	model           string
	effort          string
	resumeSessionID string
	schema          string
}

// runFixAgent is verifier's single entry point for running a repair agent
// subprocess. It constructs a runner via the configured factory (production:
// agent.New; tests: stub), runs the given prompt, and logs the outcome.
// Verifier does NOT touch the main loop's runner — Loop stops its own runner
// before calling SpawnFixAgent or ResumeIterationAgent.
func (v *Verifier) runFixAgent(run fixAgentRun) claude.Result {
	opts := logging.Opts{Domain: logging.LLM, Model: run.model}
	v.logger.Emit(opts, "%s: %s", run.announce, run.description)

	runner := v.newRunner.New()
	result, _ := runner.Run(claude.RunConfig{
		Ctx:             run.ctx,
		WorkDir:         run.workDir,
		RalphDir:        v.cfg.RalphDir,
		Prompt:          run.prompt,
		RawLog:          run.rawLogPath,
		PollInterval:    2 * time.Second,
		Timeouts:        v.cfg.Timeouts,
		Model:           run.model,
		Effort:          run.effort,
		ResumeSessionID: run.resumeSessionID,
		Schema:          run.schema,
	})

	if !result.Completed {
		v.logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: run.model}, "%s exited without completing (%s)", run.role, run.description)
	} else if result.Summary != "" {
		v.logger.Emit(opts, "%s (%s): %s", run.role, run.description, result.Summary)
	}

	return result
}

// loadVerifyPrompt reads a prompt template and performs variable
// substitution. When the template file is missing (e.g. in tests), it
// returns a key:value dump so the fix agent still gets the variables.
func (v *Verifier) loadVerifyPrompt(filename string, vars map[string]string) string {
	path := filepath.Join(v.cfg.PromptsDir, filename)
	data, err := os.ReadFile(path)
	if err != nil {
		result := ""
		for k, val := range vars {
			result += k + ": " + val + "\n"
		}
		return result
	}
	s := string(data)
	for k, val := range vars {
		s = strings.ReplaceAll(s, k, val)
	}
	return s
}

// statusFragment reads a short agent-facing status line from promptsDir,
// trimming the trailing newline. Used to append baseline test/build
// status onto the agent prompt.
func (v *Verifier) statusFragment(filename string) string {
	return strings.TrimRight(v.loadVerifyPrompt(filename, nil), "\n")
}
