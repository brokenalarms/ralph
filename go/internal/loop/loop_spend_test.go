package loop

import (
	"testing"

	"github.com/brokenalarms/ralph/internal/agent"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/workctx"
)

// Proves the configured spend cap and fallback models govern the iteration
// agent the loop builds in production.
func TestNew_DefaultRunnerCarriesSpendSettings(t *testing.T) {
	l := New(Config{
		Dirs:          workctx.New(t.TempDir(), t.TempDir()),
		MaxBudgetUSD:  2.5,
		FallbackModel: "haiku",
	}, Modules{Logger: &logging.Logger{}})

	r, ok := l.runner.(*agent.Runner)
	if !ok {
		t.Fatalf("default runner is %T", l.runner)
	}
	if r.MaxBudgetUSD != 2.5 || r.FallbackModel != "haiku" {
		t.Errorf("runner spend settings = %v / %q", r.MaxBudgetUSD, r.FallbackModel)
	}
}
