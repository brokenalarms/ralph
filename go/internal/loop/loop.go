package loop

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/brokenalarms/ralph/internal/agent"
	"github.com/brokenalarms/ralph/internal/analyzer"
	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/config"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/prompt"
	"github.com/brokenalarms/ralph/internal/ratelimit"
	"github.com/brokenalarms/ralph/internal/retry"
	"github.com/brokenalarms/ralph/internal/state"
	"github.com/brokenalarms/ralph/internal/tasks"
	"github.com/brokenalarms/ralph/internal/verifier"
	"github.com/brokenalarms/ralph/internal/verify"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// Modules is the struct form of loop.New's module-reference parameter
// list. It is the single composition point where modules from many
// packages meet: cmd/ralph/main.go constructs a Modules literal and
// passes it to loop.New, which copies each field onto Loop's private
// fields and discards the struct. After loop.New returns, the Modules
// struct no longer exists anywhere.
//
// This is the ONLY exported struct in the codebase permitted to hold
// module references. It is distinct in kind from the forbidden *Deps/
// *Opts/*Params antipattern because:
//
//   - It is owned by nobody after construction — not held on any
//     module, not stored as a field anywhere.
//   - It IS loop.New's parameter list, just packaged as a struct for
//     self-documentation and partial-override ergonomics in tests.
//   - Rule A's carve-out for loop.New's parameters applies to Modules
//     just as it does to positional parameters.
//
// Connectivity bundles the network-reachability checks the loop runs at
// startup and between iterations. Defined locally in the loop package
// (same dependency-inversion pattern as git.StateStore) so the loop
// holds no peer-module reference and no function fields. When the
// caller passes a nil Modules.Connectivity, loop.New defaults it to Loop
// itself (which delegates to git.Ops.PingGitHub and the git package's
// connectivity helpers — see Loop's CheckGitHub/IsOnline/WaitForInternet
// methods). Tests pass non-nil stub implementations to override the live
// network behavior.
type Connectivity interface {
	// CheckGitHub returns nil when GitHub is reachable; an error otherwise.
	// Run once at startup before any task execution.
	CheckGitHub(ctx context.Context) error
	// IsOnline returns whether the local network is currently reachable.
	IsOnline() bool
	// WaitForInternet blocks until the network is reachable or the context
	// is cancelled. Returns true on success, false on cancellation.
	WaitForInternet(ctx context.Context, logger *logging.Logger) bool
}

// IterationHook fires once at the start of every loop iteration. Production
// wires nothing here; it is an observability seam for tests that assert
// iteration-start ordering (nil = no-op).
type IterationHook interface {
	OnIterationStart()
}

// PostTaskHook fires after each task completes. Production has its own
// runPostTask path (driven by cfg.PostTask script + RALPH_TASK_ID env);
// this interface exists to let tests observe completions or to let
// alternative orchestrators short-circuit the script path.
type PostTaskHook interface {
	OnPostTask(ctx context.Context, taskID string, prNumber int, merged bool)
}

// WaitHook fires when the loop enters its wait-for-tasks state. Tests
// use it to detect that the wait path was reached. Production uses nil.
type WaitHook interface {
	OnWait()
}

// VerifyHook is the legacy fallback verification path used when the
// runner did not run verification via OnComplete. Production uses
// runSimpleVerifyCompletion when nil. Tests can stub this to bypass
// the test/LLM verification entirely.
type VerifyHook interface {
	Verify(ctx context.Context, dir, headBefore string) (bool, string)
}

// BinaryHasher computes the SHA-256 of the running binary on demand.
// Production uses liveBinaryHasher (reads os.Executable()); tests may
// inject a stub that returns different hashes to simulate a binary swap.
type BinaryHasher interface {
	Hash() ([]byte, error)
}

// liveBinaryHasher is the production BinaryHasher. It resolves symlinks so
// that wrapper scripts pointing at the real binary don't mask a swap.
type liveBinaryHasher struct{}

func (h *liveBinaryHasher) Hash() ([]byte, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}

// See docs/specs/orchestrator-modules.md for the full rationale on the
// Modules carve-out. Modules holds the construction-time dependencies
// the loop composes; loop.New copies each field onto Loop's private
// fields and discards the struct. The interfaces below all default to
// production implementations when nil — tests pass non-nil stubs to
// override behavior.
type Modules struct {
	State         *state.Store
	Git           git.Ops
	TaskBackend   tasks.Backend
	Logger        *logging.Logger
	Verifier      *verifier.Verifier
	Runner        claudeRunner  // nil → agent.New from Config
	Connectivity  Connectivity  // nil → live gh CLI / net checks
	IterationHook IterationHook // nil → no-op
	PostTaskHook  PostTaskHook  // nil → fallback to runPostTask script path
	WaitHook      WaitHook      // nil → no-op
	VerifyHook    VerifyHook    // nil → fallback to runSimpleVerifyCompletion
	BinaryHasher  BinaryHasher  // nil → reads os.Executable() SHA-256
	Simulator     AppSimulator  // nil → the project has no iOS Simulator
}

// AppSimulator is the project's started iOS Simulator, as far as the loop
// needs it: every agent run begins with the project's app removed, so one
// task's install and saved data never reach the next.
type AppSimulator interface {
	ResetApp(ctx context.Context) error
}

// Config holds all parameters needed by the execution loop. Pure data —
// no function fields, no module references. The behavioral injection
// points (Connectivity, hooks, runner) live on Modules.
type Config struct {
	Dirs          workctx.WorkContext
	PlanFile      string
	MaxIterations int
	AutoMerge     bool
	Evolve        bool
	CallsPerHour  int
	Timeouts      claude.Timeouts
	PostTask      string
	Notify        bool
	Wait          bool
	Verbose       bool
	WorkingModel  string
	MaxBudgetUSD  float64
	FallbackModel string
	// WorkingModelSource names what set WorkingModel (config.Config.WorkingModelSource),
	// e.g. "set by working_model in config.toml" or "built-in default". Used to
	// give the "Agent model:" log line explicit provenance when no bead
	// metadata override applies.
	WorkingModelSource    string
	Version               string
	Verify                string // when non-empty, used as the verify command instead of detecting ralph:verify scripts
	VerifyModel           string // model for the first LLM verification attempt; defaults to haiku
	VerifyEscalationModel string // model for subsequent LLM verification attempts; defaults to sonnet
	FixModel              string // model for fix agents, from attempt 1; defaults to opus

	// Simulator describes the started iOS Simulator to the agent's prompt;
	// the zero value leaves simulators out of the prompt.
	Simulator prompt.Simulator

	// Attempt limits — overrides package defaults when set.
	MaxPromptAttempts      int
	MaxIdleTimeoutFailures int
	MaxLLMVerifyAttempts   int
	MaxTestFixAttempts     int

	// Stagnation thresholds — overrides package defaults when set.
	MaxFailedStarts    int
	MaxCompactionParks int
	CascadeSkipLimit   int

	// Test/compile timeouts.
	TestIdleTimeout     time.Duration
	CompileCheckTimeout time.Duration

	// Network timeouts.
	ConnectivityCheckTimeout time.Duration
	InternetRestoreInterval  time.Duration

	// ShipRetryBackoffs overrides the default retry delays for transient GitHub
	// errors (default: 5s, 15s, 30s). Set to zero-duration slices in tests to
	// avoid sleeping.
	ShipRetryBackoffs []time.Duration

	// InfraRetryBackoffs overrides the backoff delays between infrastructure CI
	// retries (default: 1min, 2min, 4min). Set to zero-duration slices in tests
	// to avoid sleeping. The slice length defines the configured infra-retry
	// backoff schedule, but actual infra retries may also be limited by the
	// overall ship retry budget.
	InfraRetryBackoffs []time.Duration

	// PollFailureBackoffs overrides the delays between task-poll retries once
	// polling starts failing (default: 5s, 15s, 30s, 2min, 5min — the last
	// entry is the sustained rate). Set to zero-duration slices in tests to
	// avoid sleeping.
	PollFailureBackoffs []time.Duration

	// PollFailureHaltAfter bounds how long polling may keep failing before the
	// loop stops rather than retrying forever (default: 30min). A backend that
	// has been unreachable this long is not going to recover on its own.
	PollFailureHaltAfter time.Duration

	// StoreCompactInterval overrides how often the task backend's history is
	// compacted while the loop is idle (default: 7 days). Negative disables
	// compaction.
	StoreCompactInterval time.Duration
}

// Loop is the production Connectivity default, used when Modules.Connectivity
// is nil. Loop is the one struct permitted to hold module references (see
// docs/specs/orchestrator-modules.md), so the live implementation lives here
// instead of on a separate helper struct that would have to hold git.Ops
// itself. CheckGitHub delegates GitHub reachability to the injected git.Ops
// interface; IsOnline delegates local network probing to the git package's
// connectivity helpers.
//
// IsOnline and WaitForInternet honor cfg.ConnectivityCheckTimeout (typically
// 3 seconds — these are fast local-network reachability pings). CheckGitHub
// uses git.Ops.PingGitHub, which applies its own hardcoded 10-second
// timeout, because the gh api round-trip is a different kind of check (auth
// + GitHub server latency) and the same 3s budget would produce false
// negatives. The two timeouts measure different things and should not share
// a value.
var _ Connectivity = (*Loop)(nil)

func (l *Loop) CheckGitHub(ctx context.Context) error {
	return l.git.PingGitHub(ctx)
}
func (l *Loop) IsOnline() bool { return git.IsOnline(l.cfg.ConnectivityCheckTimeout) }
func (l *Loop) WaitForInternet(ctx context.Context, logger *logging.Logger) bool {
	return waitForInternet(ctx, logger, l.cfg.InternetRestoreInterval, l.cfg.ConnectivityCheckTimeout)
}

// claudeRunner abstracts the streaming-agent session for testability.
type claudeRunner interface {
	Run(cfg claude.RunConfig) (claude.Result, error)
	StopStreaming()
	InjectMessage(msg string) error
}

// CompletedTask holds summary info for a task completed during this session.
type CompletedTask struct {
	ID      string
	Title   string
	Summary string
	PRNum   int
	PRTitle string
	PRURL   string
}

// Loop orchestrates the execution phase: task selection, prompt building,
// rate limiting, branch rotation, Claude invocation, and response analysis.
//
// The logger field holds the single cross-module exception to the
// "no module objects passed through" rule. Logging is genuinely
// cross-cutting — every package needs to log — and package-level state
// would leak across parallel tests. The logger is constructed once in
// cmd/ralph/main.go and threaded into Loop and other modules at
// construction time. This is the only such exception in the codebase.
type Loop struct {
	cfg                     Config
	state                   *state.Store
	git                     git.Ops
	taskBackend             tasks.Backend
	limiter                 *ratelimit.Limiter
	runner                  claudeRunner
	verifier                *verifier.Verifier
	analyzer                *analyzer.Analyzer
	taskAttempts            []AttemptEvent // in-memory attempt events for the current task, reset per task
	taskIdleTimeouts        int            // consecutive idle timeout count for the current task
	currentTaskID           string         // tracks which task's attempts are in taskAttempts
	taskSessionID           string         // session of the current task's run that ralph interrupted while healthy; the next run resumes it
	taskInterruptReason     interruptReason
	consecutiveNoAgentIters int // incremented when an iteration ends without invoking the agent; reset on agent invocation
	logger                  *logging.Logger
	connectivity            Connectivity
	iterationHook           IterationHook
	postTaskHook            PostTaskHook
	waitHook                WaitHook
	verifyHook              VerifyHook
	binaryHasher            BinaryHasher
	simulator               AppSimulator
	startupBinaryHash       []byte
	completedTasks          []CompletedTask
	sessionSkippedIDs       map[string]bool // in-memory skip set for this session; no state.json persistence
	activeReviewers         []git.Reviewer
	reviewersDetected       bool
	skipStreakReason        tasks.SkipReason // reason of the most recent skip in the current unbroken run of consecutive skips; reset once a task succeeds
	taskEnded               bool             // the current task finished, so its worktree must go; an interrupted task never sets this and keeps its worktree for resume
	worktreeIdle            bool             // the worktree was reused for the next task and holds no task's work yet; it goes when the loop exits
	consecutivePollFailures int              // consecutive task-poll errors; reset on any successful poll
	firstPollFailureAt      time.Time        // when the current unbroken run of poll failures began; zero when polling is healthy
	pollFailureNotified     bool             // guards the one-shot notification so a long outage notifies once, not once per retry
}

// New creates an execution loop from the given configuration and module
// references. mods is the single composition point where modules from
// many packages meet — see the Modules type comment for the rule that
// carves it out from the "no module types in exported struct fields"
// prohibition. Nil interface fields on mods default to production
// implementations.
func New(cfg Config, mods Modules) *Loop {
	st := mods.State
	gm := mods.Git
	logger := mods.Logger
	taskBackend := mods.TaskBackend

	limiter := ratelimit.New(cfg.Dirs.RalphDir, cfg.CallsPerHour)

	if cfg.ConnectivityCheckTimeout == 0 {
		cfg.ConnectivityCheckTimeout = 3 * time.Second
	}
	if cfg.InternetRestoreInterval == 0 {
		cfg.InternetRestoreInterval = 30 * time.Second
	}
	if cfg.TestIdleTimeout == 0 {
		cfg.TestIdleTimeout = verify.DefaultTestIdleTimeout
	}
	if cfg.CompileCheckTimeout == 0 {
		cfg.CompileCheckTimeout = 60 * time.Second
	}

	runner := mods.Runner
	if runner == nil {
		runner = agent.New(agent.Config{
			Logger:        logger,
			ProjectDir:    cfg.Dirs.ProjectDir,
			MaxBudgetUSD:  cfg.MaxBudgetUSD,
			FallbackModel: cfg.FallbackModel,
		})
	}

	bh := mods.BinaryHasher
	if bh == nil {
		bh = &liveBinaryHasher{}
	}

	l := &Loop{
		cfg:           cfg,
		state:         st,
		git:           gm,
		taskBackend:   taskBackend,
		limiter:       limiter,
		runner:        runner,
		verifier:      mods.Verifier,
		analyzer:      analyzer.New(),
		logger:        logger,
		iterationHook: mods.IterationHook,
		postTaskHook:  mods.PostTaskHook,
		waitHook:      mods.WaitHook,
		verifyHook:    mods.VerifyHook,
		binaryHasher:  bh,
		simulator:     mods.Simulator,
	}
	if mods.Connectivity != nil {
		l.connectivity = mods.Connectivity
	} else {
		l.connectivity = l
	}
	return l
}

// SessionTasks returns the tasks completed during this session.
func (l *Loop) SessionTasks() []CompletedTask {
	return l.completedTasks
}

// emitTaskSummary prints a clean single-task completion block immediately
// when a task finishes, so each task's outcome is visible as it happens
// rather than accumulated into a session dump.
func emitTaskSummary(ct CompletedTask, log *logging.Logger) {
	fmt.Println()
	log.Phase("=== TASK COMPLETE ===")
	log.Emit(logging.Opts{}, "Task:  %s", ct.ID)
	if ct.Title != "" {
		log.Emit(logging.Opts{}, "Issue: %s", ct.Title)
	}
	if ct.Summary != "" {
		log.Emit(logging.Opts{}, "Fix:   %s", ct.Summary)
	}
	if ct.PRNum != 0 || ct.PRURL != "" {
		pr := fmt.Sprintf("PR #%d", ct.PRNum)
		if ct.PRURL != "" {
			pr = ct.PRURL
		}
		log.Emit(logging.Opts{}, "PR:    %s", pr)
	}
}

// skipTask reassigns the bead to ralph-task (config.TaskAssignee), records
// the reason as a comment, and tracks the ID in-memory for the lifetime of
// this session. The bead leaves the loop's bd ready inbox by assignment, so
// no separate skip filter is needed. Always parks — open dependents are a
// triage concern for the task manager, not a reason to refuse.
func (l *Loop) skipTask(id string, reason tasks.SkipReason, detail string) {
	if id == "" {
		return
	}
	l.taskEnded = true
	l.parkTask(id, reason, detail)
}

// parkTask does skipTask's backend bookkeeping without ending the current
// task, for a selection-time skip of a task that owns no worktree.
func (l *Loop) parkTask(id string, reason tasks.SkipReason, detail string) {
	msg := string(reason)
	if detail != "" {
		msg += ": " + detail
	}
	l.logger.Emit(logging.Opts{Domain: logging.Beads, Level: logging.Warn}, "Skipping task %s: %s", id, msg)
	if err := l.taskBackend.SkipTask(id, reason, detail); err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Beads, Level: logging.Warn}, "Failed to skip task %s in backend: %v", id, err)
	}
	l.state.ClearCurrentTask()
	if l.sessionSkippedIDs == nil {
		l.sessionSkippedIDs = make(map[string]bool)
	}
	l.sessionSkippedIDs[id] = true
}

// appWideRecurrence reports whether reason already caused a skip earlier in
// the current unbroken run of consecutive skips. A reason that has already
// exhausted one task's retries is conclusive — a second task hitting the
// same failure category should halt the loop immediately rather than burn
// its own in-task retry bracket. Empty reasons never recur.
func (l *Loop) appWideRecurrence(reason tasks.SkipReason) bool {
	return reason != "" && reason == l.skipStreakReason
}

// recordSkipStreak marks reason as having caused a skip in the current
// streak, so a later task hitting the same reason halts on first failure.
func (l *Loop) recordSkipStreak(reason tasks.SkipReason) {
	if reason != "" {
		l.skipStreakReason = reason
	}
}

// resetSkipStreak clears the streak reason once a task succeeds, breaking
// the chain of consecutive skips.
func (l *Loop) resetSkipStreak() {
	l.skipStreakReason = ""
}

// haltAppWide skips the task and halts the whole loop because reason
// already caused a skip earlier in this streak — the recurrence across
// tasks is what makes it app-wide rather than a single task's problem.
func (l *Loop) haltAppWide(taskID string, reason tasks.SkipReason, detail string) {
	l.skipTask(taskID, reason, detail)
	haltReason := "app_wide:" + string(reason)
	l.logger.Emit(logging.Opts{Domain: logging.Analyzer, Level: logging.Error}, "Halting: %s", haltReason)
	l.state.Write("status", "halted_"+haltReason)
	l.git.TagTaskEnd(taskID)
}

// ensureActiveReviewers populates l.activeReviewers on first call. Subsequent
// calls are no-ops. The loop is single-threaded so no synchronization is needed.
func (l *Loop) ensureActiveReviewers(ctx context.Context) {
	if l.reviewersDetected {
		return
	}
	l.reviewersDetected = true
	reviewers, err := l.git.DetectActiveReviewers(ctx)
	if err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "Could not detect active reviewers: %v", err)
		return
	}
	l.activeReviewers = reviewers
	for _, r := range reviewers {
		if r.AppSlug == "copilot-code-review" {
			if r.ReviewOnPush {
				l.logger.Emit(logging.Opts{Domain: logging.Git}, "Copilot code review is enabled (review_on_push=true)")
			} else {
				l.logger.Emit(logging.Opts{Domain: logging.Git}, "Copilot code review is enabled (review_on_push=false, opportunistic)")
			}
		} else {
			l.logger.Emit(logging.Opts{Domain: logging.Git}, "%s code review is enabled", r.AppSlug)
		}
	}
}

// agentRunResult carries the outcome of a single agent invocation.
type agentRunResult struct {
	prep         iterationPrompt
	result       claude.Result
	iterAction   analyzer.Action
	diffStat     string
	action       loopAction // actionDone or actionRetry if short-circuited; actionProceed otherwise
	agentInvoked bool       // true when runner.Run was actually called this iteration
}

// runAgent prepares the prompt, invokes Claude, handles run errors, and analyzes
// the outcome. If action != actionProceed, Run() should use that action directly.
// waitForRate returns true immediately if the rate limit allows the call.
// If the limit is exceeded, it waits for the reset window and returns true
// once the limit clears, or false if the context is cancelled.
func (l *Loop) waitForRate(ctx context.Context) bool {
	if l.limiter.Allowed() {
		return true
	}

	l.logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn}, "Rate limit reached (%d/%d calls this hour)", l.limiter.Count(), l.cfg.CallsPerHour)

	err := l.limiter.WaitForReset(ctx, func(secs int) {
		l.logger.Emit(logging.Opts{Domain: logging.LLM}, "Rate limit: %ds until reset", secs)
	})
	return err == nil
}

// resolveAgentModel returns the working model for the iteration agent and an
// explicit set-by phrase naming what determined it, for the log line. A
// task's "model" metadata overrides the configured working model when it
// names a recognized model family (config.ModelFamilies), reporting "set by
// bead model metadata"; otherwise (including when the metadata is
// unrecognized and a warning is logged) the model is cfg.WorkingModel and the
// source is cfg.WorkingModelSource, naming whether config.toml or the
// built-in default set it. This override applies only to the working agent —
// fix agents and the verifier always use their own configured models.
func (l *Loop) resolveAgentModel(taskID string) (model, source string) {
	if l.taskBackend == nil || taskID == "" {
		return l.cfg.WorkingModel, l.workingModelSource()
	}
	override, err := l.taskBackend.GetMetadata(taskID, "model")
	if err != nil || override == "" {
		return l.cfg.WorkingModel, l.workingModelSource()
	}
	for _, family := range config.ModelFamilies {
		if override == family {
			return override, "set by bead model metadata"
		}
	}
	l.logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn}, "Task %s has unrecognized model metadata %q, falling back to %s", taskID, override, l.cfg.WorkingModel)
	return l.cfg.WorkingModel, l.workingModelSource()
}

// resolveAgentEffort returns the effort level the task's "effort" metadata
// requests for the iteration agent, or empty strings to leave the CLI default
// in place. Like the model override, it never applies to fix agents or the
// verifier.
func (l *Loop) resolveAgentEffort(taskID string) (effort, source string) {
	if l.taskBackend == nil || taskID == "" {
		return "", ""
	}
	override, err := l.taskBackend.GetMetadata(taskID, "effort")
	if err != nil || override == "" {
		return "", ""
	}
	if !slices.Contains(config.EffortLevels, override) {
		l.logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn}, "Task %s has unrecognized effort metadata %q, using the CLI default", taskID, override)
		return "", ""
	}
	return override, "set by bead effort metadata"
}

// workingModelSource returns cfg.WorkingModelSource, falling back to the
// built-in-default label when unset (e.g. in tests that construct a Config
// literal without populating it).
func (l *Loop) workingModelSource() string {
	if l.cfg.WorkingModelSource == "" {
		return "built-in default"
	}
	return l.cfg.WorkingModelSource
}

// resetSimulatorApp removes the project's app from the simulator ahead of an
// agent run. A failed reset is logged and the run goes ahead: the agent
// reinstalls the app over whatever is there, so a stale install costs it
// clean saved data, which is not worth skipping the task for.
func (l *Loop) resetSimulatorApp(ctx context.Context) {
	if l.simulator == nil {
		return
	}
	if err := l.simulator.ResetApp(ctx); err != nil {
		l.logger.Emit(logging.Opts{Domain: logging.Loop, Level: logging.Warn}, "Simulator: could not remove the app before the agent run: %v", err)
	}
}

func (l *Loop) runAgent(ctx context.Context, task taskContext, runIteration int) agentRunResult {
	if ctx.Err() != nil {
		return agentRunResult{action: actionDone}
	}

	taskKey := task.id
	if taskKey == "" {
		taskKey = task.title
	}
	if taskKey != l.currentTaskID {
		l.taskAttempts = nil
		l.taskIdleTimeouts = 0
		l.forgetInterruptedSession()
		l.currentTaskID = taskKey
		l.analyzer.ResetForNewTask()
	}

	l.resetSimulatorApp(ctx)
	l.resetSimulatorScreenshots()

	prep, ok := l.prepareAndBuildPrompt(ctx, task.id, task.title)
	if !ok {
		l.releaseClaimForRetry(task.id)
		return agentRunResult{action: actionDone}
	}

	taskStart := time.Now()
	agentModel, modelSource := l.resolveAgentModel(task.id)
	l.logger.Emit(logging.Opts{Domain: logging.LLM, Model: agentModel}, "Agent model: %s (%s)", agentModel, modelSource)
	agentEffort, effortSource := l.resolveAgentEffort(task.id)
	if agentEffort != "" {
		l.logger.Emit(logging.Opts{Domain: logging.LLM, Model: agentModel}, "Agent effort: %s (%s)", agentEffort, effortSource)
	}
	// Set only by a completion whose simulator report was accepted, so a
	// report that was never checked cannot reach the pull request.
	var simulatorReport *claude.SimulatorReport
	runCfg := claude.RunConfig{
		Ctx:          ctx,
		Schema:       l.completionSchema(),
		WorkDir:      prep.workDir,
		RalphDir:     l.cfg.Dirs.RalphDir,
		Prompt:       prep.fullPrompt,
		TaskID:       task.id,
		RawLog:       prep.rawLogPath,
		LogFile:      logging.ActiveLogPath(l.cfg.Dirs.RalphDir, "loop"),
		Verbose:      l.cfg.Verbose,
		Model:        agentModel,
		Effort:       agentEffort,
		PollInterval: 2 * time.Second,
		Timeouts:     l.cfg.Timeouts,
		OnComplete: func(c claude.Completion) bool {
			// Stop the main runner's streaming before spawning fix-agent
			// subprocesses inside runVerifyPipeline.
			l.runner.StopStreaming()
			// The report comes first: completing it can resume the agent, and
			// what that session commits must be part of what is verified.
			report, accepted, reportSkipReason := l.acceptSimulatorReport(ctx, simulatorReportInput{
				completion: c,
				workDir:    prep.workDir,
				rawLogPath: prep.rawLogPath,
				model:      agentModel,
				effort:     agentEffort,
			})
			if !accepted {
				if reportSkipReason != "" {
					l.skipTask(task.id, tasks.SkipVerificationRejected, reportSkipReason)
				}
				return false
			}
			simulatorReport = report
			// Capture HEAD before any subsequent git operations so the
			// verify pipeline can assert this commit is still reachable.
			signalTimeHead := l.git.HeadRev()
			verified, skipReason := l.runVerifyPipeline(verifyPipelineInput{
				ctx:            ctx,
				headBefore:     prep.headBefore,
				signalTimeHead: signalTimeHead,
				workDir:        prep.workDir,
				rawLogPath:     prep.rawLogPath,
				taskID:         task.id,
				nextTask:       task.title,
				sessionID:      c.SessionID,
				agentModel:     agentModel,
				agentEffort:    agentEffort,
			})
			if skipReason != "" {
				l.skipTask(task.id, tasks.SkipVerificationRejected, skipReason)
			}
			return verified
		},
		FeedbackFile: filepath.Join(l.cfg.Dirs.RalphDir, "feedback"),
	}
	result, runErr := l.runResumingInterruptedSession(runCfg)
	result.Simulator = simulatorReport

	runAction := l.handleRunResult(ctx, result, runErr, task.id, task.title, prep.headBefore, runIteration)
	if runAction != actionProceed {
		return agentRunResult{action: runAction, prep: prep, result: result, agentInvoked: true}
	}
	elapsed := time.Since(taskStart)
	l.limiter.Increment()

	headAfter := l.git.HeadRev()
	iterState := analyzeIteration(analyzeIterationParams{
		hasDiff:      l.git.HasDiff(),
		changedFiles: l.git.ChangedFiles(prep.headBefore, headAfter),
		completed:    result.Completed,
	}, prep.rawLogPath, prep.logStart, prep.headBefore, headAfter, task.id)
	analysisResult := l.analyzer.Analyze(iterState)

	diffStat, halt, iterAction := l.processRunOutcome(result, elapsed, runIteration, prep, task.id, task.title, analysisResult, headAfter)
	if halt {
		return agentRunResult{action: actionDone, iterAction: iterAction, agentInvoked: true}
	}
	if iterAction == analyzer.Skip {
		return agentRunResult{action: actionSkip, iterAction: iterAction, agentInvoked: true}
	}

	return agentRunResult{
		prep:         prep,
		result:       result,
		iterAction:   iterAction,
		diffStat:     diffStat,
		action:       actionProceed,
		agentInvoked: true,
	}
}

// runResumingInterruptedSession runs the iteration agent described by cold.
// When ralph interrupted this task's previous run while it was healthy, the
// run instead continues that session with the resume message. A session
// Claude cannot resume attempted nothing, so it is forgotten and the cold run
// happens here, in the same pass, where no attempt or failed start is counted.
func (l *Loop) runResumingInterruptedSession(cold claude.RunConfig) (claude.Result, error) {
	if l.taskSessionID == "" {
		return l.runner.Run(cold)
	}
	sessionID := l.taskSessionID
	resumePrompt, ok := l.buildResumeInterruptedPrompt(cold.TaskID)
	if !ok {
		l.forgetInterruptedSession()
		return l.runner.Run(cold)
	}
	l.logger.Emit(logging.Opts{Domain: logging.LLM, Model: cold.Model}, "Iteration resumes interrupted session %s", sessionID)
	resumed := cold
	resumed.ResumeSessionID = sessionID
	resumed.Prompt = resumePrompt
	result, err := l.runner.Run(resumed)
	if !result.ResumeFailed {
		return result, err
	}
	l.forgetInterruptedSession()
	l.logger.Emit(logging.Opts{Domain: logging.LLM, Level: logging.Warn, Model: cold.Model}, "Interrupted session %s could not be resumed — starting the iteration cold", sessionID)
	return l.runner.Run(cold)
}

// Run executes the full iteration loop. Returns nil on normal completion
// (all tasks done, max iterations reached, or stopped). Returns an error
// for unrecoverable failures.
func (l *Loop) Run(ctx context.Context) error {
	// A task that is skipped or interrupted never reaches Ship, which is what
	// normally removes its screenshots.
	defer l.discardSimulatorScreenshots()

	if verify.DetectTestCommand(l.cfg.Verify, l.cfg.Dirs.ProjectDir) == nil {
		l.logger.Emit(logging.Opts{Level: logging.Warn}, "No verify command found in %s — add npm script \"ralph:verify\" to package.json, a Make target ralph-verify to the Makefile, or verify = in .ralph/config.toml for test-based verification. Continuing with LLM verification only.", l.cfg.Dirs.ProjectDir)
	}

	if err := l.connectivity.CheckGitHub(ctx); err != nil {
		if ctx.Err() != nil {
			l.state.Write("status", "stopped")
			return nil
		}
		return fmt.Errorf("Cannot reach GitHub (%v).\nPossible causes: VPN blocking GitHub, no internet, gh auth expired.\nFixes: disconnect VPN, check internet, or run \"gh auth login\" to refresh credentials.", err)
	}

	if err := l.git.CheckBranchNamespaceSquat(ctx); err != nil {
		return fmt.Errorf("Cannot start: %v.\nGit refs are path-like, so a branch literally named \"ralph\" blocks every push of a ralph/<task> branch with a \"directory file conflict\" rejection.\nFix: back up the SHA to another branch name, then delete the squatting ref:\n  git push origin <sha-from-above>:refs/heads/ralph-backup\n  git push origin --delete ralph", err)
	}

	if err := l.limiter.Init(); err != nil {
		return fmt.Errorf("rate limiter init: %w", err)
	}
	if err := l.initialize(ctx); err != nil {
		return err
	}

	// Recover any loop-owned in_progress beads stranded by a prior session
	// (crash, kill, or an abandon that did not release the claim). Without this
	// an orphan with no open dependents is invisible to `bd ready` and never
	// reaches detectStuckInProgress, so it stays in_progress forever.
	l.reconcileOrphanedClaims()

	if l.cfg.Evolve {
		if h, err := l.binaryHasher.Hash(); err == nil {
			l.startupBinaryHash = h
		} else {
			l.logger.Emit(logging.Opts{Domain: logging.Loop, Level: logging.Warn}, "Evolve: startup binary hash failed: %v — evolve hash guard disabled", err)
		}
	}

	st := &loopState{}
	l.completedTasks = nil
	loaded, _ := l.state.Load()
	iteration := loaded.Iteration

iterLoop:
	for {
		l.finishEndedTask(st)

		// ── Task selection ──
		completedIDs := make(map[string]bool, len(l.completedTasks))
		for _, ct := range l.completedTasks {
			completedIDs[ct.ID] = true
		}
		task, action, waited := l.selectNextTask(ctx, selectNextTaskParams{
			runIteration:  st.runIteration,
			maxIterations: l.cfg.MaxIterations,
			wait:          l.cfg.Wait,
			completedIDs:  completedIDs,
		})
		if action == actionDone {
			break
		}

		// ── End-of-wait: sync + evolve after idle wait ──
		// Fires when the loop just exited waitForTasks with a new task. Catches
		// any binary rebuild that occurred while the loop was idle between tasks.
		if waited && ctx.Err() == nil {
			if res := l.postTaskAndMaybeEvolve(ctx, task.id, 0, false); res == signalEvolve {
				break iterLoop
			}
		}

		st.runIteration++
		iteration++
		st.currentTaskID = task.id
		l.worktreeIdle = false

		// Retry counters are local variables inside runVerifyPipeline, so
		// they are naturally scoped per-iteration — no reset needed.

		// ── Worktree setup: recreate after task teardown ──
		if st.worktreeNeedsSetup {
			if err := l.git.SetupWorktree(ctx); err != nil {
				if ctx.Err() != nil {
					l.state.Write("status", "stopped")
					break
				}
				l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Error}, "SetupWorktree failed: %v", err)
				l.state.Write("status", "error")
				break
			}
			st.worktreeNeedsSetup = false
		}

		// ── Branch setup ──
		switch l.setupBranchForTask(ctx, task) {
		case branchHalt:
			break iterLoop
		case branchContinue:
			continue iterLoop
		}

		if l.iterationHook != nil {
			l.iterationHook.OnIterationStart()
		}

		l.logIterationBanner(logIterationBannerParams{
			version: l.cfg.Version,
		}, st.runIteration, l.cfg.MaxIterations, task, st.lastAction)
		l.beginIteration(task, iteration)

		// ── Resume check: does a PR already exist for this task? ──
		decision := l.resumeCheck(ctx, task)
		switch decision {
		case resumeHalt:
			break iterLoop
		case resumeHandled:
			continue
		}

		// ── Produce a completeTaskOut from one of two entry points, then run
		// the shared aftermath. An existing open PR ships through the single
		// shipAndFinalize path (no agent); otherwise the agent runs and
		// completeTask funnels into the same path. Routing the resume open-PR
		// case through shipAndFinalize is what fixes the "CI fixed but never
		// merged" stall: doShip awaits CI, runs the fix agent on failure, and
		// merges inside its retry loop — it never returns to task selection
		// (which would strand the in_progress task on an empty bd ready). ──
		var out completeTaskOut
		haveOut := false

		if decision == resumeShipExisting {
			_ = l.taskBackend.ClaimTask(task.id)
			out = l.shipAndFinalize(ctx, completeTaskParams{
				taskID:     task.id,
				nextTask:   task.title,
				workDir:    l.git.GetWorkDir(),
				rawLogPath: logging.ActiveLogPath(l.cfg.Dirs.RalphDir, "raw"),
				notify:     l.cfg.Notify,
				ralphDir:   l.cfg.Dirs.RalphDir,
			})
			haveOut = true
		} else {
			// ── Run agent ──
			agentRun := l.RunIteration(ctx, task, st.runIteration)
			st.lastAction = agentRun.iterAction
			if agentRun.agentInvoked {
				l.consecutiveNoAgentIters = 0
			} else {
				l.consecutiveNoAgentIters++
			}
			skipSignalCheck := false
			if agentRun.action != actionProceed {
				dr := l.dispatchAgentAction(ctx, task, agentRun, st)
				switch dr.action {
				case dispatchContinue:
					continue iterLoop
				case dispatchBreak:
					break iterLoop
				}
				haveOut = dr.haveOut
				out = dr.out
				skipSignalCheck = dr.skipSignalCheck
			}
			st.consecutiveSkipCount = 0

			if skipSignalCheck {
				// completeTask already ran for actionCompactionShip — skip the
				// signal-detection gate to avoid reopening the just-closed task.
			} else if agentRun.result.Completed {
				out = l.completeTask(ctx, completeTaskParams{
					result:     agentRun.result,
					headBefore: agentRun.prep.headBefore,
					workDir:    agentRun.prep.workDir,
					rawLogPath: agentRun.prep.rawLogPath,
					diffStat:   agentRun.diffStat,
					taskID:     task.id,
					nextTask:   task.title,
					notify:     l.cfg.Notify,
					ralphDir:   l.cfg.Dirs.RalphDir,
				})
				haveOut = true
			} else {
				// No accepted completion after a clean agent run: the
				// iteration ended without shipping (generic Claude failure,
				// no structured result, or verification rejected it). ClaimTask already set
				// status=in_progress at iteration start — release it so the
				// bead returns to bd ready and any local commits remain resumable.
				l.setPhaseInterrupted(task.id)
			}
		}

		// ── Shared aftermath: process the completeTaskOut from either path ──
		switch l.runAftermath(ctx, task, haveOut, out, st) {
		case aftermathContinue:
			continue
		case aftermathBreak:
			break iterLoop
		}
	}

	l.finishEndedTask(st)
	if l.worktreeIdle {
		l.teardownWorktree()
		l.worktreeIdle = false
	}

	// Catch-all: if the loop exited due to Ctrl-C and a task was in-flight,
	// set phase=interrupted so the task manager sees it as safe to update.
	if ctx.Err() != nil && st.currentTaskID != "" {
		l.setPhaseInterrupted(st.currentTaskID)
	}

	return nil
}

// doShip executes the full two-phase ship pipeline: push + PR creation (Phase 1),
// then reviewer polling and merge (Phase 2, only when AutoMerge is enabled).
// Retries up to 5 times on review fix requests or CI failures.
//
// pushedBranch is set to the worktree branch name if Phase 1's push succeeded
// (regardless of whether CreatePR then succeeded or failed). An empty
// pushedBranch means nothing was pushed to the remote. shipErr carries the
// Phase 1 push error when push was attempted and failed — callers use this to
// distinguish "push failed" (skip, work in local worktree) from "no commits"
// (safe to close). The pr_creation_failed path is separate: push succeeded
// (pushedBranch != "") but CreatePR returned an error.
// shipOutcome bundles doShip's result. Zero-value fields mean "nothing
// happened on that front" (e.g. prNumber == 0 means no PR was created;
// merged == false with shipErr == nil means a PR is open but not yet merged).
type shipOutcome struct {
	prNumber       int
	prResultURL    string
	merged         bool
	ciFailure      bool
	ciInfraFailure bool
	// localTestFailure is true when ciFailure came from the pre-merge local
	// test run rather than from GitHub checks. The bead stays open either way;
	// this distinguishes what the loop reports and keeps the red branch out of
	// the stack.
	localTestFailure bool
	stacked          bool
	pushedBranch     string
	shipErr          error
	// noNetChange is true when ship pushed the branch but found no net diff
	// against the base, so no PR was created. Distinguishes a net no-op from
	// a PR-creation failure when the bead is skipped.
	noNetChange bool
	// autoMergeDisabled is true when the loop never attempted a merge because
	// AutoMerge is off. An unmerged PR is the intended end state there, so it
	// is a classified outcome — unlike a merge that was attempted and neither
	// merged, stacked, nor reported a CI failure or conflict.
	autoMergeDisabled bool
	// conflictUnresolved is true when the merge failed on a conflict that
	// neither the auto-rebase (ResolveConflict) nor the conflict fix agent
	// (tryFixConflict) could resolve. Distinguishes "action required" from a
	// transient merge failure, so completeTask skips the bead instead of
	// closing it as merge-pending.
	conflictUnresolved bool
}

// callShip invokes git.Ship and layers connectivity and transient-GitHub-error
// retries on top: a dead connection waits for the internet to return before
// retrying once, while a transient GitHub error retries on the configured
// backoff schedule via retry.Retry.
func (l *Loop) callShip(ctx context.Context, opts git.ShipOpts) (git.ShipResult, error) {
	result, err := l.git.Ship(ctx, opts)
	if err != nil {
		if !l.connectivity.IsOnline() {
			l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "Ship failed — internet appears down")
			l.connectivity.WaitForInternet(ctx, l.logger)
			result, err = l.git.Ship(ctx, opts)
		} else if git.IsTransientGitHubError(err) {
			backoffs := l.cfg.ShipRetryBackoffs
			if backoffs == nil {
				backoffs = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}
			}
			// attempted gates the first call: the initial Ship failure
			// that got us into this branch already happened above, so
			// Retry's first fn() call is a passthrough that hands back
			// that known error rather than shipping again immediately.
			attempted := false
			retryErr := retry.Retry(ctx, retry.BackoffOpts{
				Schedule: backoffs,
				OnRetry: func(_ int, delay time.Duration) {
					l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "Ship failed with transient error (%v) — retrying in %s", err, delay)
				},
			}, git.IsTransientGitHubError, func() (bool, error) {
				if !attempted {
					attempted = true
					return false, err
				}
				result, err = l.git.Ship(ctx, opts)
				return err == nil, err
			})
			if retryErr != nil && ctx.Err() != nil {
				return result, err
			}
		}
		if err != nil {
			l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "Ship: %v", err)
		}
	}
	return result, err
}

// shipPhase1 pushes the branch and creates the PR (no merge yet), so the push
// lands before reviewer detection runs. It links the task to the PR as soon
// as one exists and kicks off lazy reviewer detection regardless of the
// AutoMerge setting.
func (l *Loop) shipPhase1(ctx context.Context, taskID, title, taskDesc, taskAccept, summary string, simulator *git.SimulatorEvidence) (git.ShipResult, error) {
	result, err := l.callShip(ctx, git.ShipOpts{
		TaskID:      taskID,
		TaskTitle:   title,
		Description: taskDesc,
		Acceptance:  taskAccept,
		Summary:     summary,
		Simulator:   simulator,
	})
	if err != nil {
		return result, err
	}

	// Link task to PR as soon as PR is available.
	if result.PRNumber != 0 && taskID != "" {
		ref := result.PRURL
		if ref == "" {
			ref = prURL(l.git.RemoteURL(), result.PRNumber)
		}
		if ref != "" {
			l.logger.Emit(logging.Opts{Domain: logging.Git}, "Linking task %s to %s (branch: %s)", taskID, ref, l.git.GetWorktreeBranch())
			if refErr := l.taskBackend.SetExternalRef(taskID, ref); refErr != nil {
				l.logger.Emit(logging.Opts{Domain: logging.Beads, Level: logging.Warn}, "SetExternalRef: %v", refErr)
			}
		}
	}

	// Reviewer detection happens after push (lazy, deferred until post-push
	// context is established) regardless of AutoMerge setting.
	l.ensureActiveReviewers(ctx)

	return result, nil
}

// shipPhase2Merge runs the CI/merge retry state machine: it ships with merge
// enabled and, on ReviewFixNeeded, CI failure, or a merge conflict, spawns the
// matching fix agent and retries — up to maxShipRetries — before giving up.
func (l *Loop) shipPhase2Merge(ctx context.Context, taskID, title, workDir, rawLogPath string, phase1 git.ShipResult) shipOutcome {
	prResultNum := phase1.PRNumber
	prResultURL := phase1.PRURL
	pushedBranch := phase1.PushedBranch

	// Seed review-addressed state from persistent store.
	reviewAddressed := make(map[string]bool)
	for _, reviewer := range l.activeReviewers {
		key := "review_addressed:" + reviewer.BotUsername + ":" + taskID
		if v, err := l.state.Read(key); err == nil && v == "true" {
			reviewAddressed[reviewer.BotUsername] = true
		}
	}

	// Retry loop: Ship may return ReviewFixNeeded or CIFailure; fix and retry.
	const maxShipRetries = 5
	infraRetryBackoffs := l.cfg.InfraRetryBackoffs
	if infraRetryBackoffs == nil {
		infraRetryBackoffs = []time.Duration{1 * time.Minute, 2 * time.Minute, 4 * time.Minute}
	}
	infraRetries := 0

	// retriggerCI pushes an empty commit to start a fresh CI run and waits
	// out the next backoff. Returns false when the wait was interrupted, in
	// which case the ship loop must abandon the retry.
	retriggerCI := func(reason string) bool {
		delay := infraRetryBackoffs[infraRetries]
		infraRetries++
		l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn},
			"%s — re-triggering CI and retrying in %s (%d/%d)",
			reason, delay, infraRetries, len(infraRetryBackoffs))
		l.git.EmptyCommit("trigger CI re-run")
		if pushErr := l.git.Push(ctx); pushErr != nil {
			l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn},
				"Push for CI re-trigger failed: %v", pushErr)
		}
		return retry.Wait(ctx, delay, nil) == nil
	}

	var mergeResult git.ShipResult
	for attempt := 0; attempt < maxShipRetries; attempt++ {
		var mergeErr error
		mergeResult, mergeErr = l.callShip(ctx, git.ShipOpts{
			PRNumber:        prResultNum,
			AutoMerge:       true,
			Reviewers:       l.activeReviewers,
			ReviewAddressed: reviewAddressed,
		})
		if mergeErr != nil {
			l.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "Ship (merge): %v", mergeErr)
			return shipOutcome{prNumber: prResultNum, prResultURL: prResultURL, pushedBranch: pushedBranch, shipErr: mergeErr}
		}
		if mergeResult.ReviewFixNeeded {
			// Review fix needed: spawn fix agent, mark addressed, retry.
			l.tryFixReviewComments(ctx, mergeResult.PendingReviewer, mergeResult.PendingReview, prResultNum, title, workDir, rawLogPath)
			l.markReviewAddressed(taskID, mergeResult.PendingReviewer)
			reviewAddressed[mergeResult.PendingReviewer] = true
			continue
		}
		if mergeResult.CIFailure && mergeResult.LocalTestDetail != nil {
			// The pre-merge local suite failed: there is no CI run to
			// re-trigger and no GitHub log for a fix agent to read. Report it
			// like a non-infrastructure CI failure so the bead stays open.
			l.logger.Emit(logging.Opts{Domain: logging.CI, Level: logging.Warn},
				"Local tests failed before merge: %v", mergeResult.LocalTestDetail)
			return shipOutcome{prNumber: prResultNum, prResultURL: prResultURL, ciFailure: true, localTestFailure: true, pushedBranch: pushedBranch}
		}
		if mergeResult.CIFailure && mergeResult.CIFailureDetail != nil {
			// Infrastructure failure (zero job steps): CI never actually ran —
			// billing, runner allocation, or a broken workflow file. The work is
			// already verified locally by baseline tests + the pre-push
			// compile check, so there is nothing for a fix agent to do.
			// Close the bead, leave the PR open, and move on — it will merge
			// when CI infrastructure recovers. Spawning an expensive fix agent
			// here wastes tokens and produces a spurious "fix agent" log line
			// that misreads as "tests are failing".
			if mergeResult.InfrastructureFailure {
				l.logger.Emit(logging.Opts{Domain: logging.CI, Level: logging.Warn},
					"CI infrastructure failure (zero job steps) — closing bead, PR open for merge when CI recovers")
				return shipOutcome{prNumber: prResultNum, prResultURL: prResultURL, ciFailure: true, ciInfraFailure: true, pushedBranch: pushedBranch}
			}
			// Step timeout (a setup step hit its timeout-minutes): CI ran, but
			// no test result was produced and no code change can fix it. Take
			// the re-trigger path directly — spawning a fix agent on the CI log
			// of a timed-out step costs tokens and has nothing to act on. Once
			// the re-trigger budget is spent and the timeout persists, fall
			// through: a repeating timeout may be a code-caused hang the fix
			// agent should see.
			if mergeResult.StepTimeoutFailure && infraRetries < len(infraRetryBackoffs) {
				if !retriggerCI("CI step timed out") {
					return shipOutcome{prNumber: prResultNum, prResultURL: prResultURL, pushedBranch: pushedBranch}
				}
				continue
			}
			// Real CI failure: spawn fix agent; if it pushed new commits, retry merge.
			fixResult := l.tryFixCI(ctx, mergeResult.CIFailureDetail, title, workDir, rawLogPath)
			if fixResult == git.CIFixApplied {
				continue
			}
			// Transient CI failure — re-trigger CI and retry with backoff.
			if fixResult == git.CIFixNoCommits && infraRetries < len(infraRetryBackoffs) {
				if !retriggerCI("Transient CI failure") {
					return shipOutcome{prNumber: prResultNum, prResultURL: prResultURL, pushedBranch: pushedBranch}
				}
				continue
			}
		}
		if mergeResult.ConflictDetail != nil {
			// Conflict fix: spawn fix agent; if it resolved and pushed, retry merge.
			if l.tryFixConflict(ctx, taskID, title, workDir, rawLogPath) {
				continue
			}
			// Agent could not resolve — give up. conflictUnresolved tells
			// completeTask this needs manual resolution: skip, don't close.
			return shipOutcome{prNumber: prResultNum, prResultURL: prResultURL, pushedBranch: pushedBranch, conflictUnresolved: true}
		}
		return shipOutcome{prNumber: prResultNum, prResultURL: prResultURL, merged: mergeResult.Merged, ciFailure: mergeResult.CIFailure, stacked: mergeResult.Stacked, pushedBranch: pushedBranch}
	}
	return shipOutcome{prNumber: prResultNum, prResultURL: prResultURL, merged: mergeResult.Merged, ciFailure: mergeResult.CIFailure, stacked: mergeResult.Stacked, pushedBranch: pushedBranch}
}

func (l *Loop) doShip(ctx context.Context, taskID, title, summary string, simulator *claude.SimulatorReport, rawLogPath, workDir string) shipOutcome {
	// The pull request is where the screenshots are kept; whatever Ship does
	// with them, none stays on this machine afterwards.
	defer l.discardSimulatorScreenshots()

	// Pre-fetch task description and acceptance criteria so git/github can
	// build the PR body internally. The orchestrator owns the data, the
	// git package owns the markdown formatting.
	var taskDesc, taskAccept string
	if taskID != "" && l.taskBackend != nil {
		taskDesc, _ = l.taskBackend.GetDescription(taskID)
		taskAccept, _ = l.taskBackend.GetAcceptance(taskID)
	}

	result, err := l.shipPhase1(ctx, taskID, title, taskDesc, taskAccept, summary, simulatorEvidence(simulator))
	// result.PushedBranch is populated by shipPR when the push leg succeeded,
	// even if CreatePR then returned an error. Thread it through so the
	// caller can distinguish "nothing was pushed" from "push landed on
	// remote but PR creation failed".
	if err != nil {
		return shipOutcome{prNumber: result.PRNumber, prResultURL: result.PRURL, pushedBranch: result.PushedBranch, shipErr: err}
	}

	if !l.cfg.AutoMerge || result.PRNumber == 0 {
		return shipOutcome{prNumber: result.PRNumber, prResultURL: result.PRURL, pushedBranch: result.PushedBranch, noNetChange: result.NoNetChange, autoMergeDisabled: !l.cfg.AutoMerge}
	}

	// Phase 2: Ship with merge enabled. Pass the PR number so Ship
	// skips push+PR and proceeds directly to reviewer poll + merge.
	return l.shipPhase2Merge(ctx, taskID, title, workDir, rawLogPath, result)
}
