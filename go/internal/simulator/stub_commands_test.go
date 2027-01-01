package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// stubCommandsConfig describes the Mac a test runs against: which tools are
// installed, which simulators exist and what the app shows.
type stubCommandsConfig struct {
	MissingTools []string
	// Devices are the simulators that already exist, by name, all shut down.
	Devices []string
	// InstalledApps are bundle ids installed on every existing simulator.
	InstalledApps []string
	// Screen is idb's description of the app's first screen, shown once the
	// app is launched.
	Screen string
	// TapScreens maps a tap position to the screen the app shows after it.
	TapScreens map[Point]string
	// UnreadableReadsAfterLaunch is how many screen reads fail straight after
	// a launch, as the simulator's accessibility service does while an app
	// starts.
	UnreadableReadsAfterLaunch int
	// BuildOutput and BuildErr are the result of the project's build command.
	BuildOutput string
	BuildErr    error
}

type stubDevice struct {
	name      string
	udid      string
	booted    bool
	installed map[string]bool
	running   bool
	// companion is idb's background process for this simulator. It starts on
	// the first idb ui command and, like the real one, survives a shutdown
	// with a touch connection that no longer works.
	companion      bool
	companionStale bool
}

// stubCommands is a stateful double of the commands boundary. It models the
// simulators on a Mac closely enough that tests assert through the same
// commands production code runs, never by reading the stub's fields.
type stubCommands struct {
	cfg             stubCommandsConfig
	devices         []*stubDevice
	screen          string
	unreadableReads int
}

func newStubCommands(cfg stubCommandsConfig) *stubCommands {
	s := &stubCommands{cfg: cfg, screen: cfg.Screen}
	for _, name := range cfg.Devices {
		device := s.addDevice(name)
		for _, bundle := range cfg.InstalledApps {
			device.installed[bundle] = true
		}
	}
	return s
}

func (s *stubCommands) addDevice(name string) *stubDevice {
	device := &stubDevice{
		name:      name,
		udid:      fmt.Sprintf("UDID-%d", len(s.devices)+1),
		installed: map[string]bool{},
	}
	s.devices = append(s.devices, device)
	return device
}

func (s *stubCommands) device(udid string) (*stubDevice, error) {
	for _, device := range s.devices {
		if device.udid == udid {
			return device, nil
		}
	}
	return nil, fmt.Errorf("invalid device: %s", udid)
}

func (s *stubCommands) LookPath(tool string) error {
	for _, missing := range s.cfg.MissingTools {
		if missing == tool {
			return errors.New("executable file not found in $PATH")
		}
	}
	return nil
}

func (s *stubCommands) Xcrun(_ context.Context, args ...string) ([]byte, error) {
	if len(args) < 2 || args[0] != "simctl" {
		return nil, fmt.Errorf("stub xcrun: unsupported %v", args)
	}
	switch args[1] {
	case "list":
		return s.list()
	case "create":
		return []byte(s.addDevice(args[2]).udid + "\n"), nil
	case "bootstatus":
		device, err := s.device(args[2])
		if err != nil {
			return nil, err
		}
		device.booted = true
		return nil, nil
	case "shutdown":
		device, err := s.device(args[2])
		if err != nil {
			return nil, err
		}
		device.booted = false
		device.running = false
		device.companionStale = device.companion
		return nil, nil
	case "uninstall":
		device, err := s.device(args[2])
		if err != nil {
			return nil, err
		}
		delete(device.installed, args[3])
		device.running = false
		return nil, nil
	case "install":
		device, err := s.device(args[2])
		if err != nil {
			return nil, err
		}
		// The stub has no bundle to read an id from, so every install is of
		// the test's one app.
		device.installed[testBundleID] = true
		return nil, nil
	case "launch":
		device, err := s.device(args[3])
		if err != nil {
			return nil, err
		}
		if !device.installed[args[4]] {
			return nil, fmt.Errorf("app %s is not installed", args[4])
		}
		device.running = true
		s.unreadableReads = s.cfg.UnreadableReadsAfterLaunch
		return nil, nil
	case "get_app_container":
		device, err := s.device(args[2])
		if err != nil {
			return nil, err
		}
		if !device.installed[args[3]] {
			return nil, errors.New("No such file or directory")
		}
		return []byte("/container\n"), nil
	}
	return nil, fmt.Errorf("stub xcrun: unsupported %v", args)
}

func (s *stubCommands) list() ([]byte, error) {
	type listed struct {
		Name  string `json:"name"`
		UDID  string `json:"udid"`
		State string `json:"state"`
	}
	devices := []listed{}
	for _, device := range s.devices {
		state := "Shutdown"
		if device.booted {
			state = "Booted"
		}
		devices = append(devices, listed{Name: device.name, UDID: device.udid, State: state})
	}
	return json.Marshal(map[string]any{
		"devices": map[string][]listed{"com.apple.CoreSimulator.SimRuntime.iOS-27-2": devices},
	})
}

func (s *stubCommands) Idb(_ context.Context, args ...string) ([]byte, error) {
	if len(args) == 4 && args[0] == "describe" && args[1] == "--udid" {
		if _, err := s.device(args[2]); err != nil {
			return nil, err
		}
		return []byte(`{"screen_dimensions":{"width":1206,"height":2622,"density":3.0,"width_points":402,"height_points":874}}`), nil
	}
	if len(args) == 2 && args[0] == "disconnect" {
		_, err := s.device(args[1])
		return nil, err
	}
	if len(args) < 4 || args[0] != "ui" || args[2] != "--udid" {
		return nil, fmt.Errorf("stub idb: unsupported %v", args)
	}
	device, err := s.device(args[3])
	if err != nil {
		return nil, err
	}
	device.companion = true
	switch args[1] {
	case "describe-all":
		if !device.running {
			return []byte("[]"), nil
		}
		if s.unreadableReads > 0 {
			s.unreadableReads--
			return nil, errors.New("The simulator's accessibility service did not answer a frontmost request within 5.0s")
		}
		return []byte(s.screen), nil
	case "tap":
		if device.companionStale {
			return nil, errors.New("The dtuhidd connection has been invalidated; events sent on it would be discarded")
		}
		x, _ := strconv.Atoi(args[4])
		y, _ := strconv.Atoi(args[5])
		if next, ok := s.cfg.TapScreens[Point{X: x, Y: y}]; ok {
			s.screen = next
		}
		return nil, nil
	}
	return nil, fmt.Errorf("stub idb: unsupported %v", args)
}

func (s *stubCommands) StopCompanion(_ context.Context, udid string) error {
	device, err := s.device(udid)
	if err != nil {
		return err
	}
	device.companion = false
	device.companionStale = false
	return nil
}

func (s *stubCommands) Shell(_ context.Context, _, _ string) ([]byte, error) {
	return []byte(s.cfg.BuildOutput), s.cfg.BuildErr
}
