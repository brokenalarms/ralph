package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/brokenalarms/ralph/internal/config"
	"github.com/brokenalarms/ralph/internal/logging"
	"github.com/brokenalarms/ralph/internal/prompt"
	"github.com/brokenalarms/ralph/internal/simulator"
)

// A shutdown that has not finished by now is left to the simulator; the loop
// is exiting and must not hang on it.
const simulatorStopTimeout = 30 * time.Second

// startSimulator boots the project's iOS Simulator when its config asks for
// one, and returns nil for every other project.
//
// The session is exported to this process's environment, not threaded through
// each spawn: agents, fix agents, the verify command and `ralph sim` are all
// children of the loop and must all act on the same simulator, and the
// environment is the one channel that reaches every one of them.
func startSimulator(ctx context.Context, cfg config.Config, log *logging.Logger) (*simulator.Simulator, prompt.Simulator, error) {
	if !cfg.IOSSimulatorEnabled() {
		return nil, prompt.Simulator{}, nil
	}

	sim := simulator.New(simulator.Config{
		Name:       "ralph " + filepath.Base(cfg.ProjectDir),
		DeviceType: cfg.IOSSimulatorDevice,
		BundleID:   cfg.IOSBundleID,
		Build:      cfg.IOSBuild,
		AppPath:    cfg.IOSAppPath,
	})
	session, err := sim.Start(ctx)
	if err != nil {
		var missing *simulator.ToolMissingError
		if errors.As(err, &missing) {
			return nil, prompt.Simulator{}, fmt.Errorf("iOS Simulator support is on (ios_simulator_device in config.toml) but %w. xcrun comes with Xcode; idb needs both `brew install facebook/fb/idb-companion` and the fb-idb Python client on PATH", err)
		}
		return nil, prompt.Simulator{}, fmt.Errorf("iOS Simulator: %w", err)
	}

	for key, value := range session.Env() {
		if err := os.Setenv(key, value); err != nil {
			return nil, prompt.Simulator{}, fmt.Errorf("iOS Simulator: export %s: %w", key, err)
		}
	}
	ralphBin, err := os.Executable()
	if err != nil {
		return nil, prompt.Simulator{}, fmt.Errorf("iOS Simulator: locate the ralph binary: %w", err)
	}

	log.Emit(logging.Opts{}, "Simulator: %s (%s)", session.Name, session.UDID)
	return sim, prompt.Simulator{
		Name:     session.Name,
		UDID:     session.UDID,
		BundleID: session.BundleID,
		RalphBin: ralphBin,
	}, nil
}

// stopSimulator runs on its own context: the loop's is already cancelled when
// the user stops it with Ctrl-C, which is exactly when the shutdown matters.
func stopSimulator(sim *simulator.Simulator, log *logging.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), simulatorStopTimeout)
	defer cancel()
	if err := sim.Stop(ctx); err != nil {
		log.Emit(logging.Opts{Level: logging.Warn}, "Simulator: %v", err)
	}
}
