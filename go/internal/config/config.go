package config

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

var Version = "0.1.0-dev"

// Model aliases passed to `claude --model`. The CLI resolves each alias to
// the latest released model in that family, so Ralph automatically picks up
// new model versions without code changes. Use full version strings (e.g.
// "claude-opus-4-6") only when reproducibility against a specific release
// is required.
const (
	ModelHaiku   = "haiku"
	ModelSonnet  = "sonnet"
	ModelOpus    = "opus"
	ModelFable   = "fable"
	ModelDefault = "default"
)

// ModelFamilies lists every recognized model family, in the order checked
// by ModelShortName.
var ModelFamilies = []string{ModelOpus, ModelSonnet, ModelHaiku, ModelFable}

// EffortLevels lists every level `claude --effort` accepts.
var EffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// ModelShortName extracts a friendly family name from a model ID string.
// "claude-sonnet-4-5-20241022" → "sonnet", "claude-haiku-4-5-20251001" → "haiku".
// Returns the full ID if no known family is found.
func ModelShortName(model string) string {
	for _, family := range ModelFamilies {
		if strings.Contains(model, family) {
			return family
		}
	}
	return model
}

// Bead assignee identities — the single source of truth for bead ownership.
// The autonomous loop works ONLY beads assigned to LoopAssignee (its inbox) and
// claims them explicitly as such. The task manager creates beads owned by
// TaskAssignee (hidden from the loop) and releases them to the loop with
// `bd update <id> --assignee=ralph-loop` once settled. The task-manager prompt
// must use these same literal strings.
const (
	LoopAssignee = "ralph-loop"
	TaskAssignee = "ralph-task"
)

// Config holds all CLI configuration matching ralph.sh's flag interface.
type Config struct {
	ProjectDir                 string
	MaxIterations              int
	Prompt                     string
	CallsPerHour               int
	UseTmux                    bool
	AutoMerge                  bool
	Evolve                     bool
	IdleTimeout                time.Duration
	IdleTimeoutProgress        time.Duration
	MaxRunDuration             time.Duration
	WatcherInterval            int
	StuckThreshold             int
	StuckConfirmationThreshold int
	StagnationThreshold        int
	TestSaturationThreshold    int
	PermissionDenialThreshold  int
	BaseBranch                 string
	Wait                       bool
	Verbose                    bool
	WorkingModel               string
	MaxBudgetUSD               float64 // 0 = no cap
	FallbackModel              string
	QoSClamp                   string
	VerifyModel                string
	VerifyEscalationModel      string
	FixModel                   string
	TaskModel                  string
	ReviewModel                string
	PostTask                   string
	Verify                     string
	// KeepBuildDirs names folders, relative to the worktree root, that survive
	// from one task's worktree into the next task's within one run, so build
	// output is reused instead of rebuilt from nothing.
	KeepBuildDirs []string
	Notify                     bool
	CIPollTimeout              time.Duration
	CIMaxWait                  time.Duration
	NoCIGracePeriod            time.Duration

	// The four ios_* keys switch on the loop's iOS Simulator support and are
	// set together or not at all (see Validate). IOSBuild runs in the task's
	// worktree and must leave the app bundle at IOSAppPath, relative to it.
	IOSSimulatorDevice string
	IOSBundleID        string
	IOSBuild           string
	IOSAppPath         string

	// Review timeouts — how long to wait for automated code reviewers.
	// Field names are neutral: the config package doesn't know about
	// specific reviewer implementations (Copilot, CodeRabbit). Those are
	// internal details of the git module.
	ReviewerGatedTimeout         time.Duration
	ReviewerOpportunisticTimeout time.Duration
	CodeRabbitReviewTimeout      time.Duration

	// Attempt limits — maximum retries before giving up or skipping.
	MaxPromptAttempts      int
	MaxIdleTimeoutFailures int
	MaxLLMVerifyAttempts   int
	MaxTestFixAttempts     int

	// Stagnation thresholds — how many failures before parking or halting.
	MaxFailedStarts    int
	MaxCompactionParks int
	CascadeSkipLimit   int

	// Test/compile timeouts.
	TestIdleTimeout     time.Duration
	CompileCheckTimeout time.Duration

	// Network timeouts for connectivity checks.
	ConnectivityCheckTimeout time.Duration
	InternetRestoreInterval  time.Duration

	// AgentHeartbeatInterval emits an agent-liveness heartbeat line when the
	// agent produces no visible output for this duration. Zero disables.
	AgentHeartbeatInterval time.Duration

	// AdminMergeOnCIInfraFailure enables admin-bypass of branch protection when
	// CI failure is classified as infrastructure-only (zero job steps). Has no
	// effect on real test failures.
	AdminMergeOnCIInfraFailure bool

	// SkipCIWait is set by the `ralph merge` subcommand (MergeFlags, not the
	// loop's own Flags registry) to skip AwaitCI polling in MergeStack.
	SkipCIWait bool

	// LogRetentionDays is the number of days to keep loop logs in the stable
	// log directory. Zero disables pruning.
	LogRetentionDays int

	cliSet map[string]bool
	// fileSet tracks which ConfigKeys were explicitly set by config.toml,
	// mirroring cliSet. Needed because a config.toml value equal to the
	// built-in default is otherwise indistinguishable from "never set" —
	// see WorkingModelSource.
	fileSet map[string]bool
}

// Defaults returns a Config with default values derived from the Flags
// registry (single source of truth). Environment variables listed in each
// FlagDef.EnvVar override the registry defaults.
func Defaults() Config {
	cfg := Config{
		ProjectDir: ".",
	}
	for i := range Flags {
		f := &Flags[i]
		if f.Default != "" {
			_ = f.Apply(&cfg, f.Default)
		}
	}
	for i := range Flags {
		f := &Flags[i]
		if f.EnvVar != "" {
			if v := os.Getenv(f.EnvVar); v != "" {
				_ = f.Apply(&cfg, v)
			}
		}
	}
	return cfg
}

// Subcommand represents a ralph subcommand (stop, feedback) parsed before flags.
type Subcommand struct {
	Name string   // "stop", "feedback", or "" for main loop
	Dir  string   // target directory
	Args []string // remaining arguments (e.g. feedback message parts)
}

// ParseSubcommand checks if the first argument is a subcommand.
// Returns the subcommand info and whether one was found.
func ParseSubcommand(args []string) (Subcommand, bool) {
	if len(args) == 0 {
		return Subcommand{}, false
	}

	switch args[0] {
	case "stop":
		return Subcommand{Name: "stop", Dir: ".", Args: args[1:]}, true
	case "feedback":
		return Subcommand{Name: "feedback", Dir: ".", Args: args[1:]}, true
	case "attach":
		return Subcommand{Name: "attach", Dir: ".", Args: args[1:]}, true
	case "task":
		return Subcommand{Name: "task", Dir: ".", Args: args[1:]}, true
	case "loop":
		return Subcommand{Name: "loop", Dir: ".", Args: args[1:]}, true
	case "resume":
		return Subcommand{Name: "resume", Dir: ".", Args: args[1:]}, true
	case "review":
		return Subcommand{Name: "review", Dir: ".", Args: args[1:]}, true
	case "merge":
		return Subcommand{Name: "merge", Dir: ".", Args: args[1:]}, true
	case "sim":
		return Subcommand{Name: "sim", Dir: ".", Args: args[1:]}, true
	case "filter-stream":
		return parseFilterStream(args), true
	default:
		return Subcommand{}, false
	}
}

// parseFilterStream handles `ralph filter-stream <rawlog>` where the argument
// is a file path, not a directory.
func parseFilterStream(args []string) Subcommand {
	sub := Subcommand{Name: "filter-stream"}
	if len(args) > 1 {
		sub.Args = args[1:]
	}
	return sub
}

// Parse processes CLI arguments into a Config using the Flags registry.
// Returns an error for unknown flags or missing values. ralph loop takes no
// positional arguments, so any leftover positional (e.g. a stray directory
// argument) is also rejected.
func Parse(args []string) (Config, error) {
	cfg := Defaults()
	cfg.cliSet = make(map[string]bool)

	positional, err := ParseFlags(Flags, &cfg, args)
	if err != nil {
		return cfg, err
	}
	if len(positional) > 0 {
		return cfg, fmt.Errorf("unknown argument: %s", positional[0])
	}

	return cfg, nil
}

// Validate checks for invalid flag combinations and required configuration.
// Call this after LoadConfigFile so that base_branch set in config.toml is visible.
func (c *Config) Validate() error {
	if c.BaseBranch == "" {
		return fmt.Errorf("base branch not set: provide --base-branch, RALPH_BASE_BRANCH env, or base_branch in config.toml")
	}
	if c.Evolve {
		if !c.AutoMerge {
			return fmt.Errorf("--evolve requires --auto-merge")
		}
		if c.UseTmux {
			return fmt.Errorf("--evolve is incompatible with --tmux")
		}
	}
	if c.AdminMergeOnCIInfraFailure && !c.AutoMerge {
		return fmt.Errorf("--admin-merge-on-ci-infra-failure requires --auto-merge")
	}
	if !ValidQoSClamp(c.QoSClamp) {
		return fmt.Errorf("qos_clamp %q is not one of %s", c.QoSClamp, strings.Join(QoSClamps, ", "))
	}
	if missing := c.missingIOSKeys(); len(missing) > 0 && len(missing) < len(iosConfigKeys) {
		return fmt.Errorf("iOS Simulator support needs all of %s in config.toml; missing: %s",
			strings.Join(iosConfigKeys, ", "), strings.Join(missing, ", "))
	}
	return nil
}

var iosConfigKeys = []string{"ios_simulator_device", "ios_bundle_id", "ios_build", "ios_app_path"}

// IOSSimulatorEnabled reports whether the project switched on iOS Simulator
// support. Call after Validate, which rejects a partial set of the keys.
func (c *Config) IOSSimulatorEnabled() bool {
	return len(c.missingIOSKeys()) == 0
}

func (c *Config) missingIOSKeys() []string {
	var missing []string
	for _, key := range iosConfigKeys {
		if configMap[key].Read(c) == "" {
			missing = append(missing, key)
		}
	}
	return missing
}

// CLISet reports whether a config key was explicitly set via CLI flags.
func (c *Config) CLISet(key string) bool {
	if c.cliSet == nil {
		return false
	}
	return c.cliSet[key]
}

// FileSet reports whether a config key was explicitly set by config.toml.
func (c *Config) FileSet(key string) bool {
	if c.fileSet == nil {
		return false
	}
	return c.fileSet[key]
}

// BaseBranchSource reports where the resolved base branch came from, for
// startup diagnostics. Call after LoadConfigFile. A CLI flag always wins, so it
// is reported first; otherwise the value came from the environment or the
// config file (config.toml takes precedence over the env var when both are set,
// since LoadConfigFile runs after Defaults applies the env var).
func (c *Config) BaseBranchSource() string {
	if c.CLISet("base_branch") {
		return "--base-branch flag"
	}
	if os.Getenv("RALPH_BASE_BRANCH") != "" {
		return "RALPH_BASE_BRANCH env"
	}
	return "config.toml"
}

// WorkingModelSource reports what set the resolved WorkingModel value, for
// provenance in log lines. Call after LoadConfigFile. working_model has no
// CLI flag or env var today, so CLISet is checked first only to future-proof
// against one being added later; in practice this falls through to fileSet
// (config.toml explicitly set working_model) or the built-in default.
func (c *Config) WorkingModelSource() string {
	if c.CLISet("working_model") {
		return "set by --working-model flag"
	}
	if c.FileSet("working_model") {
		return "set by working_model in config.toml"
	}
	return "built-in default"
}

// ErrHelp is returned when -h/--help is passed.
var ErrHelp = fmt.Errorf("help requested")

func requireArg(args []string, i int) (string, error) {
	if i+1 >= len(args) {
		return "", fmt.Errorf("option %s requires an argument", args[i])
	}
	return args[i+1], nil
}

// parseDuration parses a duration string. Accepts Go duration format (e.g.
// "10m", "30s") or bare integers interpreted as seconds.
// parseStringList reads a config.toml list value: a TOML array such as
// [".build", "build"], or a bare comma-separated list. Empty entries are dropped.
func parseStringList(s string) []string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	var out []string
	for _, item := range strings.Split(s, ",") {
		item = strings.Trim(strings.TrimSpace(item), `"'`)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func parseDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		n, err2 := strconv.Atoi(s)
		if err2 != nil {
			return 0, fmt.Errorf("must be a duration (e.g. 10m, 30s) or seconds: %s", s)
		}
		return time.Duration(n) * time.Second, nil
	}
	return d, nil
}

// configBoolTrue reports whether a config-file value for a boolean flag should
// enable it. Bool flag Apply funcs are presence-based (value-ignoring), so the
// loader must interpret the explicit config value itself. Anything not clearly
// truthy — including "false", "0", and "" — leaves the flag at its default.
func configBoolTrue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}

// LoadConfigFile reads a TOML-like config file (key = value per line) and
// applies values to the Config using the Flags registry. CLI-set values
// (tracked via cliSet) take precedence and are not overwritten.
func (c *Config) LoadConfigFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		eqIdx := strings.Index(line, "=")
		if eqIdx < 0 {
			continue
		}

		key := strings.TrimSpace(line[:eqIdx])
		value := strings.TrimSpace(line[eqIdx+1:])

		if commentIdx := strings.Index(value, "#"); commentIdx >= 0 {
			value = strings.TrimSpace(value[:commentIdx])
		}

		value = strings.Trim(value, `"'`)

		if c.cliSet != nil && c.cliSet[key] {
			continue
		}

		fd := configMap[key]
		if fd == nil {
			continue
		}
		// Boolean flags use presence-based Apply: it ignores the value and sets
		// the field true, matching the CLI where the flag's mere presence means
		// true. In a config file the value is explicit, so honor it — a falsy
		// value must leave the flag at its default (off), not enable it. Without
		// this guard, "key = false" calls Apply(c, "false") and turns the flag on.
		if fd.Kind == KindBool && !configBoolTrue(value) {
			continue
		}
		if err := fd.Apply(c, value); err != nil && fd.RejectInvalid {
			return fmt.Errorf("invalid value for %s in %s: %q: %w", key, path, value, err)
		}
		if c.fileSet == nil {
			c.fileSet = make(map[string]bool)
		}
		c.fileSet[key] = true
	}
	return scanner.Err()
}

// InitConfig generates a config.toml file at the given path with default values
// derived from the Flags registry. Returns an error if the file already exists.
func InitConfig(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("config file already exists: %s", path)
	}

	type entry struct {
		key string
		val string
	}
	var regular, commented []entry
	for _, f := range Flags {
		if f.ConfigKey == "" {
			continue
		}
		if f.Kind == KindBool {
			regular = append(regular, entry{f.ConfigKey, "false"})
		} else if f.Default != "" {
			regular = append(regular, entry{f.ConfigKey, f.Default})
		} else if f.CommentInInit {
			commented = append(commented, entry{f.ConfigKey, ""})
		}
	}
	sort.Slice(regular, func(i, j int) bool { return regular[i].key < regular[j].key })
	sort.Slice(commented, func(i, j int) bool { return commented[i].key < commented[j].key })

	var b strings.Builder
	for _, e := range regular {
		fmt.Fprintf(&b, "%s = %s\n", e.key, e.val)
	}
	for _, e := range commented {
		fmt.Fprintf(&b, "# %s = \n", e.key)
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

// QoSClamps lists the accepted qos_clamp values: the three clamps
// taskpolicy(8) -c understands, plus "none" to leave the loop unclamped.
var QoSClamps = []string{QoSClampUtility, QoSClampBackground, QoSClampMaintenance, QoSClampNone}

const (
	QoSClampUtility     = "utility"
	QoSClampBackground  = "background"
	QoSClampMaintenance = "maintenance"
	QoSClampNone        = "none"
)

// ValidQoSClamp reports whether v is one of QoSClamps.
func ValidQoSClamp(v string) bool {
	for _, c := range QoSClamps {
		if v == c {
			return true
		}
	}
	return false
}
