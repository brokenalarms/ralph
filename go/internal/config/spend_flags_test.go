package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfigToml(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Proves a user can opt into a spend cap and fallback models from config.toml.
func TestLoadConfigFile_SpendCapAndFallbackModel(t *testing.T) {
	cfg := Defaults()
	if cfg.MaxBudgetUSD != 0 || cfg.FallbackModel != "" {
		t.Fatalf("defaults must be unset, got %v / %q", cfg.MaxBudgetUSD, cfg.FallbackModel)
	}
	if err := cfg.LoadConfigFile(writeConfigToml(t, "max_budget_usd = 2.5\nfallback_model = sonnet,haiku\n")); err != nil {
		t.Fatalf("LoadConfigFile: %v", err)
	}
	if cfg.MaxBudgetUSD != 2.5 {
		t.Errorf("MaxBudgetUSD = %v, want 2.5", cfg.MaxBudgetUSD)
	}
	if cfg.FallbackModel != "sonnet,haiku" {
		t.Errorf("FallbackModel = %q, want sonnet,haiku", cfg.FallbackModel)
	}
}

// Proves a mistyped spend cap stops config loading instead of silently
// running uncapped.
func TestLoadConfigFile_RejectsInvalidMaxBudget(t *testing.T) {
	for _, val := range []string{"-1", "five", "NaN", "Inf"} {
		cfg := Defaults()
		err := cfg.LoadConfigFile(writeConfigToml(t, "max_budget_usd = "+val+"\n"))
		if err == nil || !strings.Contains(err.Error(), "max_budget_usd") {
			t.Errorf("max_budget_usd = %s: want error naming the key, got %v", val, err)
		}
	}
}

// Proves an empty max_budget_usd line leaves the cap unset.
func TestLoadConfigFile_EmptyMaxBudgetIsUnset(t *testing.T) {
	cfg := Defaults()
	if err := cfg.LoadConfigFile(writeConfigToml(t, "max_budget_usd = \n")); err != nil {
		t.Fatalf("LoadConfigFile: %v", err)
	}
	if cfg.MaxBudgetUSD != 0 {
		t.Errorf("MaxBudgetUSD = %v, want 0", cfg.MaxBudgetUSD)
	}
}

// Proves both options are discoverable in help and in a generated config.toml.
func TestSpendFlags_DiscoverableInHelpAndInitConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := InitConfig(path); err != nil {
		t.Fatal(err)
	}
	generated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	usage := FlagUsage()
	for _, key := range []string{"max_budget_usd", "fallback_model"} {
		flag := "--" + strings.ReplaceAll(key, "_", "-")
		if !strings.Contains(usage, flag) {
			t.Errorf("help text missing %s", flag)
		}
		if !strings.Contains(string(generated), "# "+key) {
			t.Errorf("generated config.toml missing commented %s", key)
		}
	}
}
