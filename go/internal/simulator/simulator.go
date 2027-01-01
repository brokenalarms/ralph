// Package simulator owns the iOS Simulator a ralph loop gives its agents: the
// one simulator's lifecycle (Simulator) and the actions an agent takes on it
// (Driver). It is the only package that runs xcrun or idb.
package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// The environment variables that carry the loop's simulator to everything the
// loop spawns: agents, the verify command and `ralph sim`.
const (
	EnvUDID     = "RALPH_SIMULATOR_UDID"
	EnvBundleID = "RALPH_IOS_BUNDLE_ID"
	EnvBuild    = "RALPH_IOS_BUILD"
	EnvAppPath  = "RALPH_IOS_APP_PATH"
)

var requiredTools = []string{"xcrun", "idb", "idb_companion"}

// Config describes the simulator a project asked for.
type Config struct {
	// Name is the simulator's own name, unique to the project so that loops
	// on different projects never share one.
	Name string
	// DeviceType is a simctl device type, such as "iPhone 17".
	DeviceType string
	BundleID   string
	Build      string
	AppPath    string
}

// Session is a started simulator together with what is needed to build,
// install and drive the project's app on it.
type Session struct {
	Name     string
	UDID     string
	BundleID string
	Build    string
	AppPath  string
}

// Env returns the session as environment variables, keyed by name.
func (s Session) Env() map[string]string {
	return map[string]string{
		EnvUDID:     s.UDID,
		EnvBundleID: s.BundleID,
		EnvBuild:    s.Build,
		EnvAppPath:  s.AppPath,
	}
}

// SessionFromEnv rebuilds the session the loop exported. It returns
// ErrNoSimulator when the environment names no simulator.
func SessionFromEnv(getenv func(string) string) (Session, error) {
	udid := getenv(EnvUDID)
	if udid == "" {
		return Session{}, ErrNoSimulator
	}
	return Session{
		UDID:     udid,
		BundleID: getenv(EnvBundleID),
		Build:    getenv(EnvBuild),
		AppPath:  getenv(EnvAppPath),
	}, nil
}

// Simulator is one project's simulator across a loop run.
type Simulator struct {
	cfg  Config
	cmds commands
	udid string
}

func New(cfg Config) *Simulator {
	return &Simulator{cfg: cfg, cmds: execCommands{}}
}

// Start finds the project's simulator, creating it on first use, and boots
// it. It returns a *ToolMissingError when xcrun or idb is not installed.
func (s *Simulator) Start(ctx context.Context) (Session, error) {
	for _, tool := range requiredTools {
		if err := s.cmds.LookPath(tool); err != nil {
			return Session{}, &ToolMissingError{Tool: tool}
		}
	}

	udid, err := s.findOrCreate(ctx)
	if err != nil {
		return Session{}, err
	}
	// bootstatus -b boots a shut-down simulator and returns once it is ready,
	// and returns at once for one that is already booted.
	if _, err := s.cmds.Xcrun(ctx, "simctl", "bootstatus", udid, "-b"); err != nil {
		return Session{}, fmt.Errorf("boot simulator %q: %w", s.cfg.Name, err)
	}
	s.udid = udid
	if err := s.resetCompanion(ctx); err != nil {
		return Session{}, err
	}

	return Session{
		Name:     s.cfg.Name,
		UDID:     udid,
		BundleID: s.cfg.BundleID,
		Build:    s.cfg.Build,
		AppPath:  s.cfg.AppPath,
	}, nil
}

func (s *Simulator) findOrCreate(ctx context.Context) (string, error) {
	out, err := s.cmds.Xcrun(ctx, "simctl", "list", "devices", "available", "-j")
	if err != nil {
		return "", fmt.Errorf("list simulators: %w", err)
	}
	var listing struct {
		Devices map[string][]struct {
			Name string `json:"name"`
			UDID string `json:"udid"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(out, &listing); err != nil {
		return "", fmt.Errorf("parse simulator list: %w", err)
	}
	for _, devices := range listing.Devices {
		for _, device := range devices {
			if device.Name == s.cfg.Name {
				return device.UDID, nil
			}
		}
	}

	created, err := s.cmds.Xcrun(ctx, "simctl", "create", s.cfg.Name, s.cfg.DeviceType)
	if err != nil {
		return "", fmt.Errorf("create simulator %q (%s): %w", s.cfg.Name, s.cfg.DeviceType, err)
	}
	return strings.TrimSpace(string(created)), nil
}

// ResetApp removes the project's app and its data, so the next agent starts
// from a clean install. Removing an app that is not installed is not an error.
func (s *Simulator) ResetApp(ctx context.Context) error {
	if _, err := s.cmds.Xcrun(ctx, "simctl", "uninstall", s.udid, s.cfg.BundleID); err != nil {
		return fmt.Errorf("uninstall %s: %w", s.cfg.BundleID, err)
	}
	return nil
}

// resetCompanion makes idb start a fresh companion for the simulator on its
// next use. idb serves each simulator through a background idb_companion
// process that outlives the simulator's shutdown; after the next boot its
// touch connection is dead, and every tap fails with "dtuhidd connection has
// been invalidated" while screen reads still work. Ending the process is not
// enough: idb also has to be told to forget it, or it keeps dialling the old
// socket.
func (s *Simulator) resetCompanion(ctx context.Context) error {
	if err := s.cmds.StopCompanion(ctx, s.udid); err != nil {
		return fmt.Errorf("stop idb companion: %w", err)
	}
	if _, err := s.cmds.Idb(ctx, "disconnect", s.udid); err != nil {
		return fmt.Errorf("reset idb companion: %w", err)
	}
	return nil
}

// Stop shuts the simulator down and keeps it for the next loop run.
func (s *Simulator) Stop(ctx context.Context) error {
	companionErr := s.resetCompanion(ctx)
	if _, err := s.cmds.Xcrun(ctx, "simctl", "shutdown", s.udid); err != nil {
		return errors.Join(companionErr, fmt.Errorf("shut down simulator %q: %w", s.cfg.Name, err))
	}
	return companionErr
}
