package loop

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/brokenalarms/ralph/internal/claude"
	"github.com/brokenalarms/ralph/internal/git"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/testutil"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// An agent that ends its turn while a background task it started is still
// running does not exit. End-to-end with a real agent process: the agent
// delivers its completion while its process is alive, and verification of
// the work starts straight away instead of after the idle watchdog fires.
func TestLoop_CompletionFromLiveAgentStartsVerificationWithoutIdleWait(t *testing.T) {
	dir, st := setupTestDir(t)
	ralphDir := filepath.Join(dir, ".ralph")
	promptsDir := filepath.Join(dir, "prompts")
	createPromptTemplates(t, promptsDir)
	agentPidFile := filepath.Join(dir, "agent.pid")
	idle := 15 * time.Second

	backend := interruptTestBackend()
	gm := git.NewStub(git.StubRepoConfig{ProjectDir: dir, WorkDir: dir, HeadRev: "before", DiffFullResult: "diff --git a/x b/x"})

	var mu sync.Mutex
	var events []string
	record := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}

	var agentStart time.Time
	logger := logging.NewWithWriter(io.Discard)
	runner := &claude.Runner{
		Logger: logger,
		CmdFactory: func(cfg claude.RunConfig, raw *os.File) *exec.Cmd {
			agentStart = time.Now()
			backend.Lock()
			backend.Completed = 1
			backend.Remaining = 0
			backend.Unlock()
			gm.CommitAll("simulated agent commit")
			completion := fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"session_id":%q,"structured_output":{"outcome":%q,"summary":"done"}}`, interruptTestSession, claude.OutcomeChanged)
			cmd := exec.Command("sh", "-c", `echo $$ > "$1"; sleep 60 & printf '%s\n' "$0"; wait`, completion, agentPidFile)
			cmd.Dir = cfg.WorkDir
			cmd.Stdout = raw
			cmd.Stderr = raw
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			return cmd
		},
	}

	cfg := Config{
		Dirs:          workctx.WorkContext{ProjectDir: dir, WorkDir: dir, RalphDir: ralphDir, PromptsDir: promptsDir},
		MaxIterations: 1,
		CallsPerHour:  80,
		Timeouts:      claude.Timeouts{Idle: idle},
	}
	var verificationAfter time.Duration
	l := New(cfg, Modules{
		State:       st,
		Git:         gm,
		TaskBackend: backend,
		Logger:      logger,
		Verifier: newTestVerifier(t, cfg, logger, verifierTestStubs{
			querier: &stubQuerier{fn: func(context.Context, string, string, string) (string, error) {
				verificationAfter = time.Since(agentStart)
				record("verification")
				return approveVerdict("looks good"), nil
			}},
		}),
		Connectivity: onlineStubConnectivity(),
		Runner:       runner,
	})

	completionSeen := make(chan struct{})
	go func() {
		defer close(completionSeen)
		rawLog := logging.ActiveLogPath(ralphDir, "raw")
		testutil.WaitFor(t, 20*time.Second, "the agent's completion", func() bool {
			data, _ := os.ReadFile(rawLog)
			return strings.Contains(string(data), `"structured_output":{`)
		})
		data, _ := os.ReadFile(agentPidFile)
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err == nil && syscall.Kill(pid, 0) == nil {
			record("completion delivered by live agent")
		}
	}()

	_ = l.Run(context.Background())
	<-completionSeen

	mu.Lock()
	defer mu.Unlock()
	want := []string{"completion delivered by live agent", "verification"}
	if !slices.Equal(events, want) {
		t.Errorf("lifecycle order = %v, want %v", events, want)
	}
	if verificationAfter >= idle {
		t.Errorf("verification started %s after the agent, want before the %s idle timeout", verificationAfter, idle)
	}
	agentPid, err := os.ReadFile(agentPidFile)
	if err != nil {
		t.Fatal(err)
	}
	testutil.WaitProcessGone(t, 2*time.Second, strings.TrimSpace(string(agentPid)))
}
