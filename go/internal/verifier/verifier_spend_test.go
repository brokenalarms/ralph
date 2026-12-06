package verifier

import (
	"testing"

	"github.com/brokenalarms/ralph/internal/agent"
	"github.com/brokenalarms/ralph/internal/logging"
)

// Proves the configured spend cap and fallback models govern both the fix
// agents and the LLM verification queries the verifier spawns in production.
func TestNew_DefaultAgentsCarrySpendSettings(t *testing.T) {
	v := New(Config{MaxBudgetUSD: 2.5, FallbackModel: "haiku"}, &logging.Logger{}, nil, nil)

	for name, spawner := range map[string]any{"fix runner": v.newRunner.New(), "querier": v.querier} {
		r, ok := spawner.(*agent.Runner)
		if !ok {
			t.Fatalf("%s is %T", name, spawner)
		}
		if r.MaxBudgetUSD != 2.5 || r.FallbackModel != "haiku" {
			t.Errorf("%s spend settings = %v / %q", name, r.MaxBudgetUSD, r.FallbackModel)
		}
	}
}
