package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadedConfig(t *testing.T, toml string) Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(toml), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg := Defaults()
	cfg.BaseBranch = "main"
	if err := cfg.LoadConfigFile(path); err != nil {
		t.Fatalf("LoadConfigFile: %v", err)
	}
	return cfg
}

// A project that is not an iOS app sets none of the ios_* keys. It must
// validate and must leave simulator support off, so its loop never looks for
// Xcode or idb and its agents are told nothing about simulators.
func TestIOSSimulator_OffByDefault(t *testing.T) {
	cfg := loadedConfig(t, "")

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if cfg.IOSSimulatorEnabled() {
		t.Error("simulator support is on with no ios_* keys set")
	}
}

// The four keys together are what an iOS project writes to switch the support
// on, including a build command that carries its own quotes and an = sign.
func TestIOSSimulator_OnWhenAllKeysSet(t *testing.T) {
	cfg := loadedConfig(t, `
ios_simulator_device = iPhone 17
ios_bundle_id = com.example.app
ios_build = xcodebuild -scheme App -destination "id=$RALPH_SIMULATOR_UDID" -derivedDataPath build build
ios_app_path = build/Build/Products/Debug-iphonesimulator/App.app
`)

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !cfg.IOSSimulatorEnabled() {
		t.Fatal("simulator support is off with every ios_* key set")
	}
	wantBuild := `xcodebuild -scheme App -destination "id=$RALPH_SIMULATOR_UDID" -derivedDataPath build build`
	if cfg.IOSBuild != wantBuild {
		t.Errorf("ios_build = %q, want %q", cfg.IOSBuild, wantBuild)
	}
}

// A half-written set would boot a simulator the agent cannot build for. The
// loop must refuse to start and name what is missing, not start with the
// support silently off or half on.
func TestIOSSimulator_PartialKeysRejected(t *testing.T) {
	cfg := loadedConfig(t, `
ios_simulator_device = iPhone 17
ios_bundle_id = com.example.app
`)

	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate accepted a partial set of ios_* keys")
	}
	for _, missing := range []string{"ios_build", "ios_app_path"} {
		if !strings.Contains(err.Error(), missing) {
			t.Errorf("error does not name missing key %s: %v", missing, err)
		}
	}
}

// A newly generated config.toml is what every project gets on its first run;
// it must not mention the ios_* keys, which would be noise outside iOS
// projects.
func TestIOSSimulator_KeysAbsentFromGeneratedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := InitConfig(path); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read generated config: %v", err)
	}
	for _, key := range iosConfigKeys {
		if strings.Contains(string(data), key) {
			t.Errorf("generated config.toml mentions %s", key)
		}
	}
}
